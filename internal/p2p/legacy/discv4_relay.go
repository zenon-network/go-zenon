package legacy

import (
	"encoding/binary"
	"errors"
	"net"
	"net/netip"
	"strconv"
	"sync"
	"time"

	"github.com/zenon-network/go-zenon-v1/internal/p2p"
)

// Relayed-endpoint filtering (LUP-172, issue #37).
//
// Every record in a PacketNeighbors reply is a third-party claim. Unfiltered, a public
// discovery peer can make this node send signed UDP PINGs (FindNode -> Bond) and open TCP
// RLPx dials (Server.maintainPeersOnce dials Lookup results) to loopback, LAN or
// cloud-metadata endpoints of the peer's choosing. The filter follows go-ethereum's
// p2p/netutil.CheckRelayIP and keeps two classifications apart, because they answer
// different questions and err in opposite directions.
//
// Sender trust (classifySenderTrust) asks how close to this host the discovery peer that
// relayed a record is. It grants privileges, so it is narrow:
//
//   - loopback trust: 127.0.0.0/8 and ::1, including IPv4-mapped ::ffff:127.0.0.0/104;
//   - LAN trust: RFC 1918 (10/8, 172.16/12, 192.168/16), IPv6 ULA fc00::/7 and link-local
//     169.254/16, fe80::/10. Packets from these sources originate inside a private routing
//     domain this host is attached to;
//   - public trust: everything else. This deliberately includes NAT64 sources
//     (64:ff9b::/96 and the RFC 8215 local-use 64:ff9b:1::/48): the embedded IPv4 address
//     lives in the translator's address space, not ours, so a translated public peer must
//     not inherit LAN trust from it. It also includes RFC 6598 shared address space
//     100.64/10, which a carrier-grade NAT shares among unrelated subscribers, deprecated
//     site-local fec0::/10, special-purpose, invalid and unknown (nil) senders. Overlay
//     networks that number hosts from 100.64/10 therefore do not learn each other's
//     100.64/10 records through discovery; configure them as seeds instead.
//
// Destination scope (classifyIPScope) asks where a probe or dial to a relayed record would
// land. It withholds privileges, so it is broad:
//
//   - invalid: never acceptable from any sender. Empty or malformed IPs, unspecified,
//     multicast (IPv6 has no broadcast; all-nodes is multicast), the IPv4 limited
//     broadcast 255.255.255.255, 0.0.0.0/8, and - checked against this host's attached
//     IPv4 prefixes, see isDirectedBroadcast - directed broadcast addresses;
//   - loopback: accepted only from a loopback-trust sender;
//   - LAN: RFC 1918, RFC 6598 CGNAT, link-local, ULA, site-local, local-use NAT64, and
//     well-known-prefix NAT64 of any of those. Accepted only from a loopback- or
//     LAN-trust sender;
//   - special: IANA special-purpose blocks that are not globally routable host addresses
//     (see specialIPv4Prefixes). Accepted only from a loopback- or LAN-trust sender;
//   - public: globally routable unicast. Accepted from every sender.
//
// IPv4-mapped IPv6 (::ffff:a.b.c.d) is classified as its IPv4 address on both sides. A
// NAT64 well-known-prefix destination (64:ff9b::/96) is classified by its embedded IPv4
// address, since that is where the translator delivers the packet.
//
// Deviation from geth: geth rejects special-purpose destinations from every sender. Here
// a loopback- or LAN-trust sender may relay them, because local devnets and the existing
// legacy tests relay documentation ranges between loopback peers, and upstream go-zenon's
// nodeFromRPC has no sender-aware filter (it drops only multicast, unspecified and UDP 0).
// A public-trust sender can still relay public destinations only, which is what closes
// the probing path.

// ipScope is the reachability class of a relayed destination IP.
type ipScope uint8

const (
	ipScopeInvalid  ipScope = iota // never a valid probe or dial target
	ipScopeLoopback                // this host
	ipScopeLAN                     // a private, shared or link-local routing domain
	ipScopeSpecial                 // IANA special-purpose, not a globally routable host
	ipScopePublic                  // globally routable unicast
)

func (s ipScope) String() string {
	switch s {
	case ipScopeInvalid:
		return "invalid"
	case ipScopeLoopback:
		return "loopback"
	case ipScopeLAN:
		return "lan"
	case ipScopeSpecial:
		return "special"
	case ipScopePublic:
		return "public"
	default:
		return "ipScope(" + strconv.Itoa(int(s)) + ")"
	}
}

// senderTrust is how far a relaying discovery peer is trusted to name local endpoints.
type senderTrust uint8

const (
	senderTrustPublic   senderTrust = iota // may relay public destinations only
	senderTrustLAN                         // may also relay LAN and special destinations
	senderTrustLoopback                    // may also relay loopback destinations
)

func (s senderTrust) String() string {
	switch s {
	case senderTrustPublic:
		return "public"
	case senderTrustLAN:
		return "lan"
	case senderTrustLoopback:
		return "loopback"
	default:
		return "senderTrust(" + strconv.Itoa(int(s)) + ")"
	}
}

var (
	ipv4LimitedBroadcast = netip.MustParseAddr("255.255.255.255")
	ipv4ThisNetwork      = netip.MustParsePrefix("0.0.0.0/8")
	ipv6GlobalUnicast    = netip.MustParsePrefix("2000::/3")
	ipv6NAT64WellKnown   = netip.MustParsePrefix("64:ff9b::/96")

	// LAN destination ranges beyond netip's IsPrivate (RFC 1918, fc00::/7) and
	// IsLinkLocalUnicast (169.254.0.0/16, fe80::/10). None of these grant sender trust.
	lanIPv4Prefixes = []netip.Prefix{
		netip.MustParsePrefix("100.64.0.0/10"), // RFC 6598 shared address space (CGNAT, overlay VPNs)
	}
	lanIPv6Prefixes = []netip.Prefix{
		netip.MustParsePrefix("fec0::/10"),      // RFC 3879 deprecated site-local
		netip.MustParsePrefix("64:ff9b:1::/48"), // RFC 8215 local-use IPv4/IPv6 translation
	}

	// IANA special-purpose ranges that are not globally routable host addresses. A superset
	// of geth p2p/netutil special4/special6; IPv6 outside 2000::/3 is also special.
	//
	// IETF protocol assignment blocks (192.0.0.0/24, 2001::/23) are excluded whole, by
	// policy. The IANA special-purpose registries mark a few entries inside them globally
	// reachable: 192.0.0.9/32 and 2001:1::1/128 (PCP anycast), 192.0.0.10/32 and
	// 2001:1::2/128 (TURN anycast), 2001:3::/32 (AMT), 2001:4:112::/48 (AS112-v6) and
	// 2001:20::/28 (ORCHIDv2), among others. Every one of them is an anycast protocol
	// service or a non-locator identifier, never a unicast host that runs a Zenon node, so
	// a discovery record naming one is bogus at best and at worst aims probes and dials at
	// shared Internet infrastructure. Honouring those exceptions would let any public peer
	// do exactly that, and excluding them costs a validator nothing. geth lists only some
	// sub-blocks; this broader exclusion is intentional and pinned by
	// TestRelaySpecialUseExclusionPolicy.
	specialIPv4Prefixes = []netip.Prefix{
		netip.MustParsePrefix("192.0.0.0/24"),    // IETF protocol assignments (whole block, see above)
		netip.MustParsePrefix("192.0.2.0/24"),    // TEST-NET-1
		netip.MustParsePrefix("192.31.196.0/24"), // AS112-v4
		netip.MustParsePrefix("192.52.193.0/24"), // AMT
		netip.MustParsePrefix("192.88.99.0/24"),  // deprecated 6to4 relay anycast
		netip.MustParsePrefix("192.175.48.0/24"), // direct delegation AS112
		netip.MustParsePrefix("198.18.0.0/15"),   // benchmarking
		netip.MustParsePrefix("198.51.100.0/24"), // TEST-NET-2
		netip.MustParsePrefix("203.0.113.0/24"),  // TEST-NET-3
		netip.MustParsePrefix("240.0.0.0/4"),     // reserved
	}
	specialIPv6Prefixes = []netip.Prefix{
		netip.MustParsePrefix("2001::/23"),     // IETF protocol assignments (whole block, see above)
		netip.MustParsePrefix("2001:db8::/32"), // documentation
		netip.MustParsePrefix("2002::/16"),     // 6to4
		netip.MustParsePrefix("3fff::/20"),     // documentation (RFC 9637)
	}

	errRelayInvalidIP = errors.New("discv4: relayed IP is not a valid unicast target")
	errRelayBroadcast = errors.New("discv4: relayed IP is a broadcast address of an attached IPv4 subnet")
	errRelayZeroPort  = errors.New("discv4: relayed node has UDP port 0")
	errRelayLoopback  = errors.New("discv4: loopback IP relayed by non-loopback sender")
	errRelayLAN       = errors.New("discv4: LAN IP relayed by non-LAN sender")
	errRelaySpecial   = errors.New("discv4: special-purpose IP relayed by non-LAN sender")
)

// classifySenderTrust classifies the UDP source IP of a discovery peer. Anything that is
// not a 4- or 16-byte loopback, RFC 1918, ULA or link-local address gets public trust.
func classifySenderTrust(ip net.IP) senderTrust {
	addr, ok := netip.AddrFromSlice(ip)
	if !ok {
		return senderTrustPublic
	}
	addr = addr.Unmap()
	switch {
	case addr.IsLoopback():
		return senderTrustLoopback
	case addr.IsPrivate(), addr.IsLinkLocalUnicast():
		return senderTrustLAN
	}
	return senderTrustPublic
}

// classifyIPScope classifies a relayed 4- or 16-byte destination IP. Any other length is
// invalid. Directed broadcast depends on this host's interfaces and is checked separately
// by isDirectedBroadcast.
func classifyIPScope(ip net.IP) ipScope {
	addr, ok := netip.AddrFromSlice(ip)
	if !ok {
		return ipScopeInvalid
	}
	return classifyAddrScope(addr.Unmap())
}

func classifyAddrScope(addr netip.Addr) ipScope {
	switch {
	case !addr.IsValid(), addr.IsUnspecified(), addr.IsMulticast():
		return ipScopeInvalid
	case addr.IsLoopback():
		return ipScopeLoopback
	case addr.Is4():
		switch {
		case addr == ipv4LimitedBroadcast, ipv4ThisNetwork.Contains(addr):
			return ipScopeInvalid
		case addr.IsPrivate(), addr.IsLinkLocalUnicast(), prefixesContain(lanIPv4Prefixes, addr):
			return ipScopeLAN
		case prefixesContain(specialIPv4Prefixes, addr):
			return ipScopeSpecial
		}
		return ipScopePublic
	case ipv6NAT64WellKnown.Contains(addr):
		// RFC 6052: traffic to the well-known prefix is translated to the embedded IPv4
		// address, so that address decides where the packet lands.
		b := addr.As16()
		return classifyAddrScope(netip.AddrFrom4([4]byte(b[12:])))
	case addr.IsPrivate(), addr.IsLinkLocalUnicast(), prefixesContain(lanIPv6Prefixes, addr):
		return ipScopeLAN
	case !ipv6GlobalUnicast.Contains(addr), prefixesContain(specialIPv6Prefixes, addr):
		return ipScopeSpecial
	}
	return ipScopePublic
}

func prefixesContain(prefixes []netip.Prefix, addr netip.Addr) bool {
	for _, p := range prefixes {
		if p.Contains(addr) {
			return true
		}
	}
	return false
}

// isDirectedBroadcast reports whether the IPv4 address addr (IPv4-mapped forms must be
// unmapped first) is a broadcast address of one of the attached IPv4 prefixes in local:
// the subnet's directed broadcast (host bits all ones) or its network address (host bits
// all zeros, which BSD-derived stacks and older Linux kernels also treat as broadcast).
// Neither is ever an assignable host address on a subnet shorter than /31. /31
// point-to-point links (RFC 3021) and /32 host routes have no broadcast address, so every
// address in them is a host and is left alone. The same IP can therefore be a broadcast
// address on one host (172.18.0.255 under 172.18.0.0/24) and an ordinary host on another
// (under 172.18.0.0/16).
func isDirectedBroadcast(addr netip.Addr, local []netip.Prefix) bool {
	if !addr.Is4() {
		return false
	}
	a := addr.As4()
	v := binary.BigEndian.Uint32(a[:])
	for _, p := range local {
		bits := p.Bits()
		if !p.Addr().Is4() || bits < 0 || bits >= 31 || !p.Contains(addr) {
			continue
		}
		host := ^uint32(0) >> uint(bits)
		if h := v & host; h == host || h == 0 {
			return true
		}
	}
	return false
}

// checkRelayIP reports whether addr, relayed in a PacketNeighbors reply by the discovery
// peer at sender, is an acceptable probe and dial target. local lists this host's
// attached IPv4 interface prefixes for the directed-broadcast check; nil skips only that
// check. A nil or malformed sender gets public trust.
func checkRelayIP(sender, addr net.IP, local []netip.Prefix) error {
	target, ok := netip.AddrFromSlice(addr)
	if !ok {
		return errRelayInvalidIP
	}
	target = target.Unmap()
	scope := classifyAddrScope(target)
	if scope == ipScopeInvalid {
		return errRelayInvalidIP
	}
	if isDirectedBroadcast(target, local) {
		return errRelayBroadcast
	}
	trust := classifySenderTrust(sender)
	switch {
	case scope == ipScopeLoopback && trust != senderTrustLoopback:
		return errRelayLoopback
	case scope == ipScopeLAN && trust == senderTrustPublic:
		return errRelayLAN
	case scope == ipScopeSpecial && trust == senderTrustPublic:
		return errRelaySpecial
	}
	return nil
}

// checkRelayNode validates a node record relayed by the discovery peer at sender. It
// rejects nil records and UDP port 0 (as upstream nodeFromRPC does), then applies
// checkRelayIP.
func checkRelayNode(sender net.IP, n *p2p.Enode, local []netip.Prefix) error {
	if n == nil {
		return errRelayInvalidIP
	}
	if n.UDP == 0 {
		return errRelayZeroPort
	}
	return checkRelayIP(sender, n.IP, local)
}

// localIPv4Prefixes returns this host's attached IPv4 interface prefixes for the
// directed-broadcast check, or nil when no lookup is configured.
func (d *DiscoveryV4) localIPv4Prefixes() []netip.Prefix {
	if d.localPrefixes == nil {
		return nil
	}
	return d.localPrefixes()
}

// ifacePrefixTTL bounds how stale the cached interface prefix list may be. Interfaces
// (container bridges, VPN tunnels) change rarely, while relay checks run per record.
const ifacePrefixTTL = 30 * time.Second

// ifacePrefixCache caches the host's IPv4 interface prefixes for relay filtering. load is
// net.InterfaceAddrs in production; tests substitute it.
type ifacePrefixCache struct {
	load func() ([]net.Addr, error)
	now  func() time.Time
	ttl  time.Duration

	mu       sync.Mutex
	loaded   bool
	expires  time.Time
	prefixes []netip.Prefix
}

func newIfacePrefixCache(now func() time.Time) *ifacePrefixCache {
	return &ifacePrefixCache{load: net.InterfaceAddrs, now: now, ttl: ifacePrefixTTL}
}

// get returns the cached prefixes, reloading them once the TTL has passed. A failed
// reload keeps the previous list until the next TTL expiry. The returned slice is shared
// and must not be modified.
func (c *ifacePrefixCache) get() []netip.Prefix {
	now := c.now()
	c.mu.Lock()
	defer c.mu.Unlock()
	if c.loaded && now.Before(c.expires) {
		return c.prefixes
	}
	if addrs, err := c.load(); err == nil {
		c.prefixes = ipv4InterfacePrefixes(addrs)
	}
	c.loaded = true
	c.expires = now.Add(c.ttl)
	return c.prefixes
}

// ipv4InterfacePrefixes extracts the masked IPv4 prefixes from interface addresses as
// returned by net.InterfaceAddrs. IPv6 entries, non-IPNet entries and non-canonical masks
// are skipped.
func ipv4InterfacePrefixes(addrs []net.Addr) []netip.Prefix {
	var out []netip.Prefix
	for _, a := range addrs {
		ipn, ok := a.(*net.IPNet)
		if !ok || ipn == nil {
			continue
		}
		ip, ok := netip.AddrFromSlice(ipn.IP)
		if !ok {
			continue
		}
		ip = ip.Unmap()
		if !ip.Is4() {
			continue
		}
		ones, bits := ipn.Mask.Size()
		switch {
		case bits == 32:
		case bits == 128 && ones >= 96:
			ones -= 96
		default:
			continue
		}
		out = append(out, netip.PrefixFrom(ip, ones).Masked())
	}
	return out
}
