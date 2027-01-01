package switcher

import (
	"bytes"
	"context"
	"errors"
	"fmt"
	"net"
	"slices"
	"sync/atomic"
	"testing"
	"time"

	golibp2p "github.com/libp2p/go-libp2p"
	"github.com/libp2p/go-libp2p/core/host"
	"github.com/libp2p/go-libp2p/core/peer"
	"github.com/libp2p/go-libp2p/p2p/muxer/yamux"
	"github.com/libp2p/go-libp2p/p2p/security/noise"
	"github.com/libp2p/go-libp2p/p2p/transport/tcp"

	"github.com/zenon-network/go-zenon/internal/p2p"
	"github.com/zenon-network/go-zenon/internal/p2p/legacy"
	"github.com/zenon-network/go-zenon/internal/p2p/libp2p"
	"github.com/zenon-network/go-zenon/internal/types"
)

func mustKey(t *testing.T) *p2p.PrivateKey {
	t.Helper()
	k, err := p2p.GeneratePrivateKey()
	if err != nil {
		t.Fatalf("GeneratePrivateKey: %v", err)
	}
	t.Cleanup(k.Zeroize)
	return k
}

func freeLoopbackAddr(t *testing.T) string {
	t.Helper()
	ln, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		t.Fatalf("net.Listen: %v", err)
	}
	addr := ln.Addr().String()
	_ = ln.Close()
	return addr
}

func TestSwitcherLiveCutoverSamePortAndRetryBackoff(t *testing.T) {
	t.Parallel()
	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()

	keySw := mustKey(t)
	keyLegacyPeer := mustKey(t)
	keyLibp2pPeer := mustKey(t)

	// Shared TCP port bound first by LegacyServer, then cleanly released and rebound by Libp2pServer!
	sharedAddr := freeLoopbackAddr(t)

	legacyGotMsg := make(chan p2p.Msg, 1)
	libp2pGotMsg := make(chan p2p.Msg, 1)

	var sporkActive atomic.Bool
	swappedCh := make(chan p2p.Server, 1)
	var attempts atomic.Int32

	sharedProto := p2p.Protocol{
		Name:    "eth",
		Version: 61,
		Length:  9,
		Run: func(peer p2p.Peer, rw p2p.MsgReadWriter) error {
			msg, err := rw.ReadMsg()
			if err != nil {
				return err
			}
			if bytes.Equal(msg.Payload, []byte{0xc1, 0x01}) {
				legacyGotMsg <- msg
			} else if bytes.Equal(msg.Payload, []byte{0xc1, 0x02}) {
				libp2pGotMsg <- msg
			}
			_, err = rw.ReadMsg()
			return err
		},
	}

	lpCfg := libp2p.ServerConfig{
		Key:        keySw,
		Name:       "switcher-node",
		ListenAddr: sharedAddr,
		Protocols:  []p2p.Protocol{sharedProto},
		DisableDHT: true,
	}

	sw, err := NewServer(Config{
		Key:     keySw,
		Backend: ModeAuto,
		Legacy: legacy.ServerConfig{
			Key:         keySw,
			Name:        "switcher-node",
			ListenAddr:  sharedAddr,
			Protocols:   []p2p.Protocol{sharedProto},
			NoDiscovery: true,
		},
		Libp2p: lpCfg,
		IsSporkActive: func(id types.SporkId) bool {
			return id == types.Libp2pSpork && sporkActive.Load()
		},
		PollInterval:  25 * time.Millisecond,
		SwapRetryBase: 20 * time.Millisecond,
		SwapRetryMax:  80 * time.Millisecond,
		// Fail the first libp2p construction attempt to prove retry backoff recovers cleanly!
		NewLibp2p: func() (p2p.Server, error) {
			if attempts.Add(1) == 1 {
				return nil, errors.New("simulated transient bind error")
			}
			return libp2p.NewServer(lpCfg)
		},
		OnSwapped: func(active p2p.Server) {
			swappedCh <- active
		},
	})
	if err != nil {
		t.Fatalf("NewServer: %v", err)
	}

	if err := sw.Start(ctx); err != nil {
		t.Fatalf("sw.Start: %v", err)
	}
	defer sw.Stop()

	if sw.ActiveBackend() != ModeLegacy {
		t.Fatalf("initial backend = %q, want %q", sw.ActiveBackend(), ModeLegacy)
	}
	if sw.SelfID() != keySw.NodeID() {
		t.Fatal("SelfID mismatch")
	}

	// 1. Verify Legacy DevP2P works before Libp2pSpork activates
	legPeer, err := legacy.NewServer(legacy.ServerConfig{
		Key:         keyLegacyPeer,
		Name:        "legacy-client",
		ListenAddr:  "127.0.0.1:0",
		NoDiscovery: true,
		Protocols: []p2p.Protocol{{
			Name:    "eth",
			Version: 61,
			Length:  9,
			Run: func(peer p2p.Peer, rw p2p.MsgReadWriter) error {
				if err := p2p.Send(rw, 0x10, []byte{0xc1, 0x01}); err != nil {
					return err
				}
				_, err := rw.ReadMsg()
				return err
			},
		}},
	})
	if err != nil {
		t.Fatal(err)
	}
	if err := legPeer.Start(ctx); err != nil {
		t.Fatal(err)
	}
	defer legPeer.Stop()

	if err := sw.AddPeer(legPeer.SelfEnode()); err != nil {
		t.Fatalf("sw.AddPeer(legacy): %v", err)
	}
	select {
	case m := <-legacyGotMsg:
		if m.Code != 0x10 {
			t.Fatalf("unexpected legacy msg code 0x%x", m.Code)
		}
	case <-time.After(5 * time.Second):
		t.Fatal("timed out waiting for legacy message pre-cutover")
	}

	// 2. Activate Libp2pSpork -> Switcher stops LegacyServer outside mu, retries transient error,
	//    and binds Libp2pServer on the EXACT same port!
	sporkActive.Store(true)

	select {
	case <-swappedCh:
	case <-time.After(5 * time.Second):
		t.Fatal("timed out waiting for live cutover to libp2p")
	}
	if sw.ActiveBackend() != ModeLibp2p {
		t.Fatalf("post-cutover backend = %q, want %q", sw.ActiveBackend(), ModeLibp2p)
	}
	if attempts.Load() < 2 {
		t.Fatalf("expected >= 2 libp2p start attempts (testing backoff retry), got %d", attempts.Load())
	}

	// 3. Connect a real Libp2pServer peer post-cutover and verify /znn/eth/1 traffic!
	lpPeer, err := libp2p.NewServer(libp2p.ServerConfig{
		Key:        keyLibp2pPeer,
		Name:       "libp2p-client",
		ListenAddr: "127.0.0.1:0",
		DisableDHT: true,
		Protocols: []p2p.Protocol{{
			Name:    "eth",
			Version: 61,
			Length:  9,
			Run: func(peer p2p.Peer, rw p2p.MsgReadWriter) error {
				if err := p2p.Send(rw, 0x10, []byte{0xc1, 0x02}); err != nil {
					return err
				}
				_, err := rw.ReadMsg()
				return err
			},
		}},
	})
	if err != nil {
		t.Fatal(err)
	}
	if err := lpPeer.Start(ctx); err != nil {
		t.Fatal(err)
	}
	defer lpPeer.Stop()

	if err := sw.AddPeer(lpPeer.ListenAddr()); err != nil {
		t.Fatalf("sw.AddPeer(libp2p): %v", err)
	}
	select {
	case m := <-libp2pGotMsg:
		if m.Code != 0x10 {
			t.Fatalf("unexpected libp2p msg code 0x%x", m.Code)
		}
	case <-time.After(5 * time.Second):
		t.Fatal("timed out waiting for libp2p message post-cutover")
	}
	if sw.PeerCount() != 1 {
		t.Fatalf("post-cutover PeerCount = %d, want 1", sw.PeerCount())
	}

	// Clean idempotent Stop
	if err := sw.Stop(); err != nil {
		t.Fatalf("sw.Stop: %v", err)
	}
	if err := sw.Stop(); err != nil {
		t.Fatalf("second sw.Stop: %v", err)
	}
}

func TestSwitcherModesAndStopDuringRetryBackoff(t *testing.T) {
	t.Parallel()
	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()

	key := mustKey(t)

	// Invalid backend mode rejected
	if _, err := NewServer(Config{Key: key, Backend: "bogus"}); !errors.Is(err, ErrInvalidBackendMode) {
		t.Fatalf("expected ErrInvalidBackendMode, got %v", err)
	}

	// "auto" with Libp2pSpork already active starts directly in libp2p mode
	swDirect, err := NewServer(Config{
		Key:     key,
		Backend: "",
		Libp2p: libp2p.ServerConfig{
			Key:        key,
			ListenAddr: "127.0.0.1:0",
			DisableDHT: true,
		},
		IsSporkActive: func(id types.SporkId) bool {
			return id == types.Libp2pSpork
		},
	})
	if err != nil {
		t.Fatal(err)
	}
	if err := swDirect.Start(ctx); err != nil {
		t.Fatal(err)
	}
	if swDirect.ActiveBackend() != ModeLibp2p {
		t.Fatalf("expected direct libp2p start, got %q", swDirect.ActiveBackend())
	}
	if err := swDirect.Stop(); err != nil {
		t.Fatal(err)
	}

	// Explicit "legacy" mode must stay on legacy even when Libp2pSpork is active!
	swLegacyOnly, err := NewServer(Config{
		Key:     mustKey(t),
		Backend: ModeLegacy,
		Legacy: legacy.ServerConfig{
			ListenAddr:  "127.0.0.1:0",
			NoDiscovery: true,
		},
		IsSporkActive: func(id types.SporkId) bool {
			return id == types.Libp2pSpork
		},
		PollInterval: 10 * time.Millisecond,
	})
	if err != nil {
		t.Fatal(err)
	}
	if err := swLegacyOnly.Start(ctx); err != nil {
		t.Fatal(err)
	}
	time.Sleep(50 * time.Millisecond)
	if swLegacyOnly.ActiveBackend() != ModeLegacy {
		t.Fatalf("explicit legacy mode swapped unexpectedly to %q", swLegacyOnly.ActiveBackend())
	}
	if err := swLegacyOnly.Stop(); err != nil {
		t.Fatal(err)
	}

	// Stop during a long swap retry backoff (60s) must return immediately without hanging!
	var retrying atomic.Bool
	swBackoff, err := NewServer(Config{
		Key:     mustKey(t),
		Backend: ModeAuto,
		Legacy: legacy.ServerConfig{
			ListenAddr:  "127.0.0.1:0",
			NoDiscovery: true,
		},
		IsSporkActive: func(id types.SporkId) bool {
			return id == types.Libp2pSpork && retrying.Load()
		},
		PollInterval:  10 * time.Millisecond,
		SwapRetryBase: 60 * time.Second,
		SwapRetryMax:  60 * time.Second,
		NewLibp2p: func() (p2p.Server, error) {
			return nil, errors.New("always failing during backoff test")
		},
	})
	if err != nil {
		t.Fatal(err)
	}
	if err := swBackoff.Start(ctx); err != nil {
		t.Fatal(err)
	}
	retrying.Store(true)
	time.Sleep(40 * time.Millisecond)

	startStop := time.Now()
	if err := swBackoff.Stop(); err != nil {
		t.Fatalf("swBackoff.Stop: %v", err)
	}
	if elapsed := time.Since(startStop); elapsed > 2*time.Second {
		t.Fatalf("Stop() during 60s swap backoff took %v (expected immediate cancel)", elapsed)
	}
}

func TestBuildCutoverBootstrapPeersInboundOutboundAndSeeders(t *testing.T) {
	t.Parallel()
	selfKey := mustKey(t)
	outKey := mustKey(t)
	inKey := mustKey(t)
	seedKey := mustKey(t)

	outPID, err := libp2p.PeerIDFromNodeID(outKey.NodeID())
	if err != nil {
		t.Fatal(err)
	}
	inPID, err := libp2p.PeerIDFromNodeID(inKey.NodeID())
	if err != nil {
		t.Fatal(err)
	}
	seedPID, err := libp2p.PeerIDFromNodeID(seedKey.NodeID())
	if err != nil {
		t.Fatal(err)
	}

	peers := []p2p.PeerInfo{
		// Outbound peer: RemoteAddr TCP port is the dialable listen port (35995)
		{
			ID:         outKey.NodeID(),
			RemoteAddr: "198.51.100.10:35995",
			ListenPort: 35995,
			Inbound:    false,
		},
		// Inbound peer: RemoteAddr has client's ephemeral TCP port (59123), ListenPort has advertised 35996!
		{
			ID:         inKey.NodeID(),
			RemoteAddr: "203.0.113.20:59123",
			ListenPort: 35996,
			Inbound:    true,
		},
		// Self ID must be skipped
		{
			ID:         selfKey.NodeID(),
			RemoteAddr: "198.51.100.99:35995",
			ListenPort: 35995,
		},
	}

	discKey := mustKey(t)
	discPID, err := libp2p.PeerIDFromNodeID(discKey.NodeID())
	if err != nil {
		t.Fatal(err)
	}
	discNodes := []*p2p.Enode{
		nil,
		{ID: discKey.NodeID(), IP: net.ParseIP("192.0.2.44"), TCP: 35998},
		// Duplicate of the outbound peer's endpoint must be deduplicated.
		{ID: outKey.NodeID(), IP: net.ParseIP("198.51.100.10"), TCP: 35995},
		{ID: selfKey.NodeID(), IP: net.ParseIP("192.0.2.45"), TCP: 35995},
	}

	seedEnode := fmt.Sprintf("enode://%s@192.0.2.33:35997", seedKey.NodeID().Hex())
	selfEnode := fmt.Sprintf("enode://%s@192.0.2.34:35997", selfKey.NodeID().Hex())

	assertList := func(name string, got, want []string) {
		t.Helper()
		if len(got) != len(want) {
			t.Fatalf("%s len = %d (%v), want %d (%v)", name, len(got), got, len(want), want)
		}
		for i := range want {
			if got[i] != want[i] {
				t.Fatalf("%s[%d] = %q, want %q", name, i, got[i], want[i])
			}
		}
	}

	// Dynamic legacy peers and discovery entries become (non-exempt) dial hints only.
	assertList("BuildCutoverDialHints", BuildCutoverDialHints(selfKey.NodeID(), peers, discNodes), []string{
		fmt.Sprintf("/ip4/198.51.100.10/tcp/35995/p2p/%s", outPID.String()),
		fmt.Sprintf("/ip4/203.0.113.20/tcp/35996/p2p/%s", inPID.String()),
		fmt.Sprintf("/ip4/192.0.2.44/tcp/35998/p2p/%s", discPID.String()),
	})
	// Only operator-configured Seeders become (exempt) bootstrap peers.
	assertList("BuildCutoverBootstrapPeers", BuildCutoverBootstrapPeers(selfKey.NodeID(),
		[]string{seedEnode, " " + seedEnode + " ", selfEnode, "enode://bad"}), []string{
		fmt.Sprintf("/ip4/192.0.2.33/tcp/35997/p2p/%s", seedPID.String()),
	})

	// A hint that duplicates a bootstrap entry is dropped from the hint list.
	boot := []string{fmt.Sprintf("/ip4/192.0.2.33/tcp/35997/p2p/%s", seedPID.String())}
	hints := []string{boot[0], fmt.Sprintf("/ip4/192.0.2.44/tcp/35998/p2p/%s", discPID.String())}
	assertList("withoutStrings", withoutStrings(hints, boot), hints[1:])
}

func TestSwitcherTwoNodeAutoReconnectAcrossSporkWithEmptyBootstrapPeers(t *testing.T) {
	t.Parallel()
	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()

	keyA := mustKey(t)
	keyB := mustKey(t)
	addrA := freeLoopbackAddr(t)
	addrB := freeLoopbackAddr(t)

	var sporkActive atomic.Bool
	postSporkMsgOnB := make(chan p2p.Msg, 4)

	makeProto := func(isNodeA bool) p2p.Protocol {
		return p2p.Protocol{
			Name:    "eth",
			Version: 61,
			Length:  9,
			Run: func(peer p2p.Peer, rw p2p.MsgReadWriter) error {
				if isNodeA && sporkActive.Load() {
					_ = p2p.Send(rw, 0x10, []byte{0xc1, 0x99})
				}
				for {
					msg, err := rw.ReadMsg()
					if err != nil {
						return err
					}
					if !isNodeA && bytes.Equal(msg.Payload, []byte{0xc1, 0x99}) {
						select {
						case postSporkMsgOnB <- msg:
						default:
						}
					}
				}
			},
		}
	}

	// Neither swA nor swB has ANY Libp2p.BootstrapPeers configured!
	swA, err := NewServer(Config{
		Key:     keyA,
		Backend: ModeAuto,
		Legacy: legacy.ServerConfig{
			Key:         keyA,
			Name:        "sw-a",
			ListenAddr:  addrA,
			Protocols:   []p2p.Protocol{makeProto(true)},
			NoDiscovery: true,
		},
		Libp2p: libp2p.ServerConfig{
			Key:               keyA,
			Name:              "sw-a",
			ListenAddr:        addrA,
			Protocols:         []p2p.Protocol{makeProto(true)},
			MinConnectedPeers: 1,
			DialLoopInterval:  30 * time.Millisecond,
			DisableDHT:        true,
		},
		IsSporkActive: func(id types.SporkId) bool {
			return id == types.Libp2pSpork && sporkActive.Load()
		},
		PollInterval:  25 * time.Millisecond,
		SwapRetryBase: 20 * time.Millisecond,
		SwapRetryMax:  80 * time.Millisecond,
	})
	if err != nil {
		t.Fatal(err)
	}
	swB, err := NewServer(Config{
		Key:     keyB,
		Backend: ModeAuto,
		Legacy: legacy.ServerConfig{
			Key:         keyB,
			Name:        "sw-b",
			ListenAddr:  addrB,
			Protocols:   []p2p.Protocol{makeProto(false)},
			NoDiscovery: true,
		},
		Libp2p: libp2p.ServerConfig{
			Key:               keyB,
			Name:              "sw-b",
			ListenAddr:        addrB,
			Protocols:         []p2p.Protocol{makeProto(false)},
			MinConnectedPeers: 1,
			DialLoopInterval:  30 * time.Millisecond,
			DisableDHT:        true,
		},
		IsSporkActive: func(id types.SporkId) bool {
			return id == types.Libp2pSpork && sporkActive.Load()
		},
		PollInterval:  25 * time.Millisecond,
		SwapRetryBase: 20 * time.Millisecond,
		SwapRetryMax:  80 * time.Millisecond,
	})
	if err != nil {
		t.Fatal(err)
	}

	if err := swA.Start(ctx); err != nil {
		t.Fatal(err)
	}
	defer swA.Stop()
	if err := swB.Start(ctx); err != nil {
		t.Fatal(err)
	}
	defer swB.Stop()

	// Pre-spork: connect A -> B over Legacy DevP2P
	enodeB := fmt.Sprintf("enode://%s@%s", keyB.NodeID().Hex(), addrB)
	if err := swA.AddPeer(enodeB); err != nil {
		t.Fatalf("swA.AddPeer(B): %v", err)
	}
	deadline := time.Now().Add(5 * time.Second)
	for (swA.PeerCount() < 1 || swB.PeerCount() < 1) && time.Now().Before(deadline) {
		time.Sleep(15 * time.Millisecond)
	}
	if swA.PeerCount() != 1 || swB.PeerCount() != 1 {
		t.Fatalf("pre-spork peer counts = (%d, %d), want (1, 1)", swA.PeerCount(), swB.PeerCount())
	}

	// Activate Libp2pSpork WITHOUT any manual AddPeer call!
	// Both nodes must migrate their connected Legacy peers into (non-exempt) Libp2p.DialHints,
	// swap to libp2p on the same ports, and automatically reconnect over /znn/eth/1!
	sporkActive.Store(true)

	select {
	case m := <-postSporkMsgOnB:
		if m.Code != 0x10 {
			t.Fatalf("unexpected post-spork msg code 0x%x", m.Code)
		}
	case <-time.After(8 * time.Second):
		t.Fatalf("timed out waiting for automatic post-spork libp2p reconnect & msg (A backend=%q peers=%d hints=%v; B backend=%q peers=%d hints=%v)",
			swA.ActiveBackend(), swA.PeerCount(), swA.DialHints(),
			swB.ActiveBackend(), swB.PeerCount(), swB.DialHints(),
		)
	}

	if swA.ActiveBackend() != ModeLibp2p || swB.ActiveBackend() != ModeLibp2p {
		t.Fatalf("backends = (%q, %q), want (%q, %q)", swA.ActiveBackend(), swB.ActiveBackend(), ModeLibp2p, ModeLibp2p)
	}
	pidB, _ := libp2p.PeerIDFromNodeID(keyB.NodeID())
	pidA, _ := libp2p.PeerIDFromNodeID(keyA.NodeID())
	wantHintA := fmt.Sprintf("/ip4/127.0.0.1/tcp/%s/p2p/%s", mustPort(t, addrA), pidA)
	wantHintB := fmt.Sprintf("/ip4/127.0.0.1/tcp/%s/p2p/%s", mustPort(t, addrB), pidB)
	if hints := swA.DialHints(); len(hints) != 1 || hints[0] != wantHintB {
		t.Fatalf("swA migrated DialHints = %v, want [%s]", hints, wantHintB)
	}
	// B saw A inbound: the hint must use A's advertised listen port, not its ephemeral source port.
	if hints := swB.DialHints(); len(hints) != 1 || hints[0] != wantHintA {
		t.Fatalf("swB migrated DialHints = %v, want inbound peer A's listen port & ID [%s]", hints, wantHintA)
	}
	// Migrated dynamic peers must NOT be promoted to origin-cap-exempt bootstrap peers (LUP-179).
	if boot := swA.BootstrapPeers(); len(boot) != 0 {
		t.Fatalf("swA BootstrapPeers = %v, want none (migrated legacy peers must stay non-exempt)", boot)
	}
	if boot := swB.BootstrapPeers(); len(boot) != 0 {
		t.Fatalf("swB BootstrapPeers = %v, want none (migrated legacy peers must stay non-exempt)", boot)
	}
}

func mustPort(t *testing.T, hostPort string) string {
	t.Helper()
	_, port, err := net.SplitHostPort(hostPort)
	if err != nil {
		t.Fatalf("SplitHostPort(%q): %v", hostPort, err)
	}
	return port
}

func newRawLibp2pHost(t *testing.T, k *p2p.PrivateKey) host.Host {
	t.Helper()
	lpKey, err := libp2p.Secp256k1PrivKeyToLibp2p(k)
	if err != nil {
		t.Fatalf("Secp256k1PrivKeyToLibp2p: %v", err)
	}
	h, err := golibp2p.New(
		golibp2p.Identity(lpKey),
		golibp2p.ListenAddrStrings("/ip4/127.0.0.1/tcp/0"),
		golibp2p.NoTransports,
		golibp2p.Transport(tcp.NewTCPTransport),
		golibp2p.Security(noise.ID, noise.New),
		golibp2p.Muxer("/yamux/1.0.0", yamux.DefaultTransport),
		golibp2p.DisableRelay(),
	)
	if err != nil {
		t.Fatalf("golibp2p.New: %v", err)
	}
	t.Cleanup(func() { _ = h.Close() })
	return h
}

// firstInboundEthFrame dials target as identity k, opens /znn/eth/1 and returns the
// first frame target sends: a ProtoHandshake when the inbound stream passed admission
// guards, or a Disc frame when it was rejected.
func firstInboundEthFrame(ctx context.Context, t *testing.T, k *p2p.PrivateKey, target peer.AddrInfo) p2p.Msg {
	t.Helper()
	h := newRawLibp2pHost(t, k)
	if err := h.Connect(ctx, target); err != nil {
		t.Fatalf("raw host Connect: %v", err)
	}
	st, err := h.NewStream(ctx, target.ID, libp2p.EthStreamProtocolID)
	if err != nil {
		t.Fatalf("raw host NewStream: %v", err)
	}
	defer func() { _ = st.Reset() }()
	_ = st.SetReadDeadline(time.Now().Add(3 * time.Second))
	msg, err := libp2p.ReadStreamFrame(st, libp2p.HandshakePayloadCap)
	if err != nil {
		t.Fatalf("ReadStreamFrame: %v", err)
	}
	return msg
}

// holdingEthProtocol is an eth/61 protocol that keeps the peer until its stream ends.
func holdingEthProtocol() p2p.Protocol {
	return p2p.Protocol{
		Name:    "eth",
		Version: 61,
		Length:  9,
		Run: func(peer p2p.Peer, rw p2p.MsgReadWriter) error {
			for {
				if _, err := rw.ReadMsg(); err != nil {
					return err
				}
			}
		},
	}
}

// startLegacyPeer starts a legacy server for k on an OS-assigned loopback port and dials
// target (an enode:// URL), so it becomes an inbound legacy peer there.
func startLegacyPeer(ctx context.Context, t *testing.T, k *p2p.PrivateKey, target string) *legacy.LegacyServer {
	t.Helper()
	srv, err := legacy.NewServer(legacy.ServerConfig{
		Key:         k,
		Name:        "legacy-peer",
		ListenAddr:  "127.0.0.1:0",
		Protocols:   []p2p.Protocol{holdingEthProtocol()},
		NoDiscovery: true,
	})
	if err != nil {
		t.Fatal(err)
	}
	if err := srv.Start(ctx); err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = srv.Stop() })
	if err := srv.AddPeer(target); err != nil {
		t.Fatal(err)
	}
	return srv
}

// startLibp2pAt starts a libp2p server for k on listenAddr ("127.0.0.1:0" for an
// OS-assigned port).
func startLibp2pAt(ctx context.Context, t *testing.T, k *p2p.PrivateKey, name, listenAddr string) *libp2p.Libp2pServer {
	t.Helper()
	srv, err := libp2p.NewServer(libp2p.ServerConfig{
		Key:        k,
		Name:       name,
		ListenAddr: listenAddr,
		Protocols:  []p2p.Protocol{holdingEthProtocol()},
		DisableDHT: true,
	})
	if err != nil {
		t.Fatal(err)
	}
	if err := srv.Start(ctx); err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = srv.Stop() })
	return srv
}

func waitUntil(t *testing.T, what string, cond func() bool) {
	t.Helper()
	deadline := time.Now().Add(5 * time.Second)
	for !cond() && time.Now().Before(deadline) {
		time.Sleep(15 * time.Millisecond)
	}
	if !cond() {
		t.Fatalf("timed out waiting for %s", what)
	}
}

// newCutoverSwitcher builds an auto-mode switcher for keySw whose legacy and libp2p
// backends both bind OS-assigned loopback ports. Its libp2p backend has
// maxInbound = 6 - min(2, 3) = 4 and maxInboundPerOrigin = max(4/4, 2) = 2, with the
// loopback origin exemption off. The returned channel receives the server on cutover.
func newCutoverSwitcher(
	ctx context.Context, t *testing.T, keySw *p2p.PrivateKey, seeders []string, sporkActive *atomic.Bool,
) (*SwitcherServer, <-chan p2p.Server) {
	t.Helper()
	swappedCh := make(chan p2p.Server, 1)
	sw, err := NewServer(Config{
		Key:     keySw,
		Backend: ModeAuto,
		Legacy: legacy.ServerConfig{
			Key:         keySw,
			Name:        "sw",
			ListenAddr:  "127.0.0.1:0",
			Protocols:   []p2p.Protocol{holdingEthProtocol()},
			Seeders:     seeders,
			NoDiscovery: true,
		},
		Libp2p: libp2p.ServerConfig{
			Key:                      keySw,
			Name:                     "sw",
			ListenAddr:               "127.0.0.1:0",
			Protocols:                []p2p.Protocol{holdingEthProtocol()},
			MaxPeers:                 6,
			MinConnectedPeers:        2,
			EnforceLoopbackOriginCap: true,
			DisableDHT:               true,
		},
		IsSporkActive: func(id types.SporkId) bool {
			return id == types.Libp2pSpork && sporkActive.Load()
		},
		PollInterval:  25 * time.Millisecond,
		SwapRetryBase: 20 * time.Millisecond,
		SwapRetryMax:  80 * time.Millisecond,
		OnSwapped: func(active p2p.Server) {
			swappedCh <- active
		},
	})
	if err != nil {
		t.Fatal(err)
	}
	if err := sw.Start(ctx); err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = sw.Stop() })
	return sw, swappedCh
}

// fillInboundOrigin connects n libp2p peers inbound to sw, filling its 127.0.0.0/16
// origin group, and waits until sw reports base+n peers.
func fillInboundOrigin(ctx context.Context, t *testing.T, sw *SwitcherServer, base, n int) {
	t.Helper()
	for i := 0; i < n; i++ {
		filler := startLibp2pAt(ctx, t, mustKey(t), fmt.Sprintf("filler-%d", i), "127.0.0.1:0")
		if err := filler.AddPeer(sw.ListenAddr()); err != nil {
			t.Fatal(err)
		}
		want := base + i + 1
		waitUntil(t, fmt.Sprintf("inbound filler %d on sw", i), func() bool { return sw.PeerCount() == want })
	}
}

// TestSwitcherCutoverMigratedLegacyPeersDialedButOriginCapped is the LUP-179 (#43)
// regression: legacy peers migrated across Libp2pSpork cutover must still be dialed
// promptly, but must NOT be promoted to bootstrap peers, whose IDs are permanently exempt
// from libp2p's per-origin inbound cap. Operator-configured legacy Seeders stay exempt.
func TestSwitcherCutoverMigratedLegacyPeersDialedButOriginCapped(t *testing.T) {
	t.Parallel()
	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()

	keySw := mustKey(t)
	keyLive := mustKey(t)     // migrated legacy peer already serving libp2p at cutover
	keyMigrated := mustKey(t) // migrated (inbound) legacy peer that later dials back in over libp2p
	keySeeder := mustKey(t)   // operator-configured legacy Seeder

	// The Seeder endpoint is deliberately unreachable: a released port. Even if another
	// process binds it later, it cannot authenticate as keySeeder.
	addrSeeder := freeLoopbackAddr(t)

	var sporkActive atomic.Bool
	seederEnode := fmt.Sprintf("enode://%s@%s", keySeeder.NodeID().Hex(), addrSeeder)
	sw, swappedCh := newCutoverSwitcher(ctx, t, keySw, []string{seederEnode}, &sporkActive)

	// Pre-spork: both legacy peers (bound on OS-assigned ports) dial the switcher, so
	// they are inbound legacy peers at sw.
	swEnode := fmt.Sprintf("enode://%s@%s", keySw.NodeID().Hex(), sw.ListenAddr())
	legLive := startLegacyPeer(ctx, t, keyLive, swEnode)
	legMigrated := startLegacyPeer(ctx, t, keyMigrated, swEnode)
	addrLive := legLive.ListenAddr()
	addrMigrated := legMigrated.ListenAddr()
	waitUntil(t, "2 inbound legacy peers on sw", func() bool { return sw.PeerCount() == 2 })

	// Both legacy peers disconnect right before cutover (they stay in sw's 2-minute
	// RecentPeers window). keyLive re-binds its advertised port with libp2p, as a node
	// that already swapped would; that re-bind of a just-released port is inherent to
	// the scenario.
	if err := legLive.Stop(); err != nil {
		t.Fatal(err)
	}
	if err := legMigrated.Stop(); err != nil {
		t.Fatal(err)
	}
	waitUntil(t, "legacy peers to disconnect from sw", func() bool { return sw.PeerCount() == 0 })
	startLibp2pAt(ctx, t, keyLive, "live", addrLive)

	sporkActive.Store(true)
	select {
	case <-swappedCh:
	case <-time.After(8 * time.Second):
		t.Fatal("timed out waiting for libp2p cutover")
	}

	pidLive, _ := libp2p.PeerIDFromNodeID(keyLive.NodeID())
	pidMigrated, _ := libp2p.PeerIDFromNodeID(keyMigrated.NodeID())
	pidSeeder, _ := libp2p.PeerIDFromNodeID(keySeeder.NodeID())
	wantHints := map[string]bool{
		fmt.Sprintf("/ip4/127.0.0.1/tcp/%s/p2p/%s", mustPort(t, addrLive), pidLive): true,
		// Inbound legacy peer: advertised listen port, not its ephemeral source port.
		fmt.Sprintf("/ip4/127.0.0.1/tcp/%s/p2p/%s", mustPort(t, addrMigrated), pidMigrated): true,
	}
	hints := sw.DialHints()
	if len(hints) != len(wantHints) {
		t.Fatalf("DialHints = %v, want %d migrated legacy peers", hints, len(wantHints))
	}
	for _, h := range hints {
		if !wantHints[h] {
			t.Fatalf("unexpected DialHints entry %q (all: %v)", h, hints)
		}
	}
	wantBoot := fmt.Sprintf("/ip4/127.0.0.1/tcp/%s/p2p/%s", mustPort(t, addrSeeder), pidSeeder)
	if boot := sw.BootstrapPeers(); len(boot) != 1 || boot[0] != wantBoot {
		t.Fatalf("BootstrapPeers = %v, want only the configured Seeder [%s] (migrated peers must not be exempt)", boot, wantBoot)
	}

	// 1. The migrated hint is dialed promptly at cutover (outbound from sw).
	waitUntil(t, "sw to dial migrated hint peer", func() bool {
		peers := sw.Peers()
		return len(peers) == 1 && peers[0].ID == keyLive.NodeID() && !peers[0].Inbound
	})

	// 2. Fill sw's 127.0.0.0/16 inbound origin group (maxInboundPerOrigin = 2).
	swAI, err := peer.AddrInfoFromString(sw.ListenAddr())
	if err != nil {
		t.Fatalf("sw.ListenAddr %q: %v", sw.ListenAddr(), err)
	}
	fillInboundOrigin(ctx, t, sw, 1, 2)

	// 3. The migrated legacy identity dialing in over libp2p is NOT exempt: rejected by the origin cap.
	msg := firstInboundEthFrame(ctx, t, keyMigrated, *swAI)
	if msg.Code != p2p.DiscMsgCode {
		t.Fatalf("migrated legacy peer inbound first frame code = 0x%x, want Disc (origin cap must apply, LUP-179)", msg.Code)
	}
	if r, err := p2p.DecodeDiscReason(msg.Payload); err != nil || r != p2p.DiscTooManyPeers {
		t.Fatalf("migrated legacy peer DiscReason = %v (err %v), want %v", r, err, p2p.DiscTooManyPeers)
	}

	// 4. Control: the operator-configured Seeder identity remains an exempt bootstrap peer and
	//    passes the full origin group to reach the handshake.
	if msg := firstInboundEthFrame(ctx, t, keySeeder, *swAI); msg.Code != p2p.HandshakeMsgCode {
		t.Fatalf("configured Seeder inbound first frame code = 0x%x, want ProtoHandshake (bootstrap exemption)", msg.Code)
	}
}

// TestBuildCutoverDialHintsSkipsInboundWithoutListenPort (LUP-179 review): an inbound
// legacy peer that advertised listen port 0 has only its ephemeral source port in
// RemoteAddr, which is not dialable, so it yields no hint. Outbound peers still use their
// RemoteAddr port, falling back to the advertised port.
func TestBuildCutoverDialHintsSkipsInboundWithoutListenPort(t *testing.T) {
	t.Parallel()
	selfKey := mustKey(t)
	inZeroKey, outZeroKey, outFallbackKey := mustKey(t), mustKey(t), mustKey(t)
	outZeroPID, err := libp2p.PeerIDFromNodeID(outZeroKey.NodeID())
	if err != nil {
		t.Fatal(err)
	}
	outFallbackPID, err := libp2p.PeerIDFromNodeID(outFallbackKey.NodeID())
	if err != nil {
		t.Fatal(err)
	}

	got := BuildCutoverDialHints(selfKey.NodeID(), []p2p.PeerInfo{
		// Inbound, advertised port 0: RemoteAddr's 59123 is an ephemeral source port.
		{ID: inZeroKey.NodeID(), RemoteAddr: "203.0.113.20:59123", ListenPort: 0, Inbound: true},
		// Outbound, advertised port 0: the dialed RemoteAddr port is the listener.
		{ID: outZeroKey.NodeID(), RemoteAddr: "198.51.100.10:35995", ListenPort: 0, Inbound: false},
		// Outbound without a RemoteAddr port: falls back to the advertised port.
		{ID: outFallbackKey.NodeID(), RemoteAddr: "198.51.100.11:0", ListenPort: 35996, Inbound: false},
	}, nil)
	want := []string{
		fmt.Sprintf("/ip4/198.51.100.10/tcp/35995/p2p/%s", outZeroPID),
		fmt.Sprintf("/ip4/198.51.100.11/tcp/35996/p2p/%s", outFallbackPID),
	}
	if len(got) != len(want) {
		t.Fatalf("BuildCutoverDialHints = %v, want %v", got, want)
	}
	for i := range want {
		if got[i] != want[i] {
			t.Fatalf("BuildCutoverDialHints[%d] = %q, want %q", i, got[i], want[i])
		}
	}
}

// TestSwitcherCutoverReachesMovedSeederViaLiveHint (LUP-179 review): a configured legacy
// Seeder whose configured endpoint is stale, but which connected from a new endpoint
// before cutover, is reached at that new endpoint after cutover (its exempt bootstrap
// entry and its migrated hint are dialed as one target) and keeps its configured
// origin-cap exemption.
func TestSwitcherCutoverReachesMovedSeederViaLiveHint(t *testing.T) {
	t.Parallel()
	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()

	keySw := mustKey(t)
	keyMoved := mustKey(t)

	// Stale configured endpoint: a released port that cannot authenticate as keyMoved.
	staleAddr := freeLoopbackAddr(t)
	var sporkActive atomic.Bool
	sw, swappedCh := newCutoverSwitcher(ctx, t, keySw,
		[]string{fmt.Sprintf("enode://%s@%s", keyMoved.NodeID().Hex(), staleAddr)}, &sporkActive)

	// Pre-spork: the Seeder connects from its new endpoint, then swaps to libp2p there.
	swEnode := fmt.Sprintf("enode://%s@%s", keySw.NodeID().Hex(), sw.ListenAddr())
	legMoved := startLegacyPeer(ctx, t, keyMoved, swEnode)
	movedAddr := legMoved.ListenAddr()
	waitUntil(t, "moved Seeder to connect to sw over legacy", func() bool { return sw.PeerCount() == 1 })
	if err := legMoved.Stop(); err != nil {
		t.Fatal(err)
	}
	waitUntil(t, "moved Seeder to disconnect from sw", func() bool { return sw.PeerCount() == 0 })
	lpMoved := startLibp2pAt(ctx, t, keyMoved, "moved", movedAddr)

	sporkActive.Store(true)
	select {
	case <-swappedCh:
	case <-time.After(8 * time.Second):
		t.Fatal("timed out waiting for libp2p cutover")
	}

	pidMoved, err := libp2p.PeerIDFromNodeID(keyMoved.NodeID())
	if err != nil {
		t.Fatal(err)
	}
	wantBoot := fmt.Sprintf("/ip4/127.0.0.1/tcp/%s/p2p/%s", mustPort(t, staleAddr), pidMoved)
	wantHint := fmt.Sprintf("/ip4/127.0.0.1/tcp/%s/p2p/%s", mustPort(t, movedAddr), pidMoved)
	if boot := sw.BootstrapPeers(); len(boot) != 1 || boot[0] != wantBoot {
		t.Fatalf("BootstrapPeers = %v, want the configured stale Seeder [%s]", boot, wantBoot)
	}
	if hints := sw.DialHints(); len(hints) != 1 || hints[0] != wantHint {
		t.Fatalf("DialHints = %v, want the live endpoint [%s]", hints, wantHint)
	}

	// 1. sw connects to the Seeder at its live endpoint despite the stale configured one.
	waitUntil(t, "sw to dial the moved Seeder", func() bool {
		peers := sw.Peers()
		return len(peers) == 1 && peers[0].ID == keyMoved.NodeID() && !peers[0].Inbound &&
			peers[0].RemoteAddr == fmt.Sprintf("/ip4/127.0.0.1/tcp/%s", mustPort(t, movedAddr))
	})

	// 2. The Seeder identity keeps its configured exemption: after it disconnects and the
	//    origin group fills, a fresh identity is rejected but the Seeder is admitted.
	if err := lpMoved.Stop(); err != nil {
		t.Fatal(err)
	}
	waitUntil(t, "moved Seeder to disconnect from libp2p sw", func() bool { return sw.PeerCount() == 0 })
	swAI, err := peer.AddrInfoFromString(sw.ListenAddr())
	if err != nil {
		t.Fatalf("sw.ListenAddr %q: %v", sw.ListenAddr(), err)
	}
	fillInboundOrigin(ctx, t, sw, 0, 2)
	if msg := firstInboundEthFrame(ctx, t, mustKey(t), *swAI); msg.Code != p2p.DiscMsgCode {
		t.Fatalf("control identity first frame code = 0x%x, want Disc (origin group full)", msg.Code)
	}
	if msg := firstInboundEthFrame(ctx, t, keyMoved, *swAI); msg.Code != p2p.HandshakeMsgCode {
		t.Fatalf("moved Seeder first frame code = 0x%x, want ProtoHandshake (bootstrap exemption)", msg.Code)
	}
}

// The first 12 DefaultBootstrapPeers must stay the libp2p form of DefaultSeeders, so the
// two lists name the same nodes and cutover migration adds no duplicates.
func TestDefaultBootstrapPeersMatchSeedersAndParse(t *testing.T) {
	t.Parallel()
	if len(p2p.DefaultBootstrapPeers) != 16 {
		t.Fatalf("len(DefaultBootstrapPeers) = %d, want 16", len(p2p.DefaultBootstrapPeers))
	}
	fromSeeders := BuildCutoverBootstrapPeers(p2p.NodeID{}, p2p.DefaultSeeders)
	if !slices.Equal(p2p.DefaultBootstrapPeers[:12], fromSeeders) {
		t.Fatalf("first 12 DefaultBootstrapPeers differ from converted DefaultSeeders:\n got:  %v\n want: %v",
			p2p.DefaultBootstrapPeers[:12], fromSeeders)
	}
	seen := make(map[peer.ID]string, len(p2p.DefaultBootstrapPeers))
	for _, raw := range p2p.DefaultBootstrapPeers {
		ai, err := peer.AddrInfoFromString(raw)
		if err != nil {
			t.Fatalf("%s: %v", raw, err)
		}
		if _, err := libp2p.NodeIDFromPeerID(ai.ID); err != nil {
			t.Fatalf("%s: not a secp256k1 node identity: %v", raw, err)
		}
		if prev, dup := seen[ai.ID]; dup {
			t.Fatalf("duplicate peer ID in %s and %s", prev, raw)
		}
		seen[ai.ID] = raw
	}
}
