package libp2p

import (
	"bytes"
	"context"
	"crypto/rand"
	"encoding/binary"
	"errors"
	"fmt"
	"net"
	"strings"
	"testing"
	"time"

	golibp2p "github.com/libp2p/go-libp2p"
	lp2pcrypto "github.com/libp2p/go-libp2p/core/crypto"
	"github.com/libp2p/go-libp2p/core/host"
	"github.com/libp2p/go-libp2p/core/network"
	"github.com/libp2p/go-libp2p/core/peer"
	"github.com/libp2p/go-libp2p/p2p/muxer/yamux"
	"github.com/libp2p/go-libp2p/p2p/security/noise"
	"github.com/libp2p/go-libp2p/p2p/transport/tcp"
	ma "github.com/multiformats/go-multiaddr"

	"github.com/zenon-network/go-zenon-v1/internal/common"
	"github.com/zenon-network/go-zenon-v1/internal/p2p"
	"github.com/zenon-network/go-zenon-v1/internal/storage"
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

func mustPeerID(t *testing.T) peer.ID {
	t.Helper()
	k := mustKey(t)
	lpKey, err := Secp256k1PrivKeyToLibp2p(k)
	if err != nil {
		t.Fatalf("Secp256k1PrivKeyToLibp2p: %v", err)
	}
	pid, err := peer.IDFromPrivateKey(lpKey)
	if err != nil {
		t.Fatalf("peer.IDFromPrivateKey: %v", err)
	}
	return pid
}

func TestOriginGroupAndSlotMath(t *testing.T) {
	t.Parallel()
	if got := ReservedOutbound(16, 60); got != 16 {
		t.Fatalf("ReservedOutbound(16,60) = %d, want 16", got)
	}
	if got := ReservedOutbound(40, 60); got != 30 {
		t.Fatalf("ReservedOutbound(40,60) = %d, want 30", got)
	}
	if got := MaxInbound(16, 60); got != 44 {
		t.Fatalf("MaxInbound(16,60) = %d, want 44", got)
	}
	if got := MaxInboundPerOrigin(44); got != 11 {
		t.Fatalf("MaxInboundPerOrigin(44) = %d, want 11", got)
	}
	if got := MaxInboundPerOrigin(4); got != 2 {
		t.Fatalf("MaxInboundPerOrigin(4) = %d, want 2", got)
	}

	// IPv4 /16 public (not exempt)
	a4, _ := ma.NewMultiaddr("/ip4/198.51.100.7/tcp/35995")
	g, ex := OriginGroup(a4)
	if g != "ipv4:198.51.0.0/16" || ex {
		t.Fatalf("public IPv4 = (%q, %v), want (ipv4:198.51.0.0/16, false)", g, ex)
	}

	// IPv4 private & loopback (exempt)
	aPriv, _ := ma.NewMultiaddr("/ip4/10.20.30.40/tcp/35995")
	if _, ex := OriginGroup(aPriv); !ex {
		t.Fatal("private IPv4 should be exempt")
	}
	aLoop, _ := ma.NewMultiaddr("/ip4/127.0.0.1/tcp/35995")
	if _, ex := OriginGroup(aLoop); !ex {
		t.Fatal("loopback IPv4 should be exempt")
	}

	// IPv6 /48 public (not exempt)
	a6, _ := ma.NewMultiaddr("/ip6/2001:db8:abcd:1234::1/tcp/35995")
	g6, ex6 := OriginGroup(a6)
	if g6 != "ipv6:2001:db8:abcd::/48" || ex6 {
		t.Fatalf("public IPv6 = (%q, %v), want (ipv6:2001:db8:abcd::/48, false)", g6, ex6)
	}

	// Relayed
	aRelay, _ := ma.NewMultiaddr("/ip4/198.51.100.1/tcp/35995/p2p-circuit")
	if gr, exr := OriginGroup(aRelay); gr != OriginRelayed || exr {
		t.Fatalf("relayed = (%q, %v), want (relayed, false)", gr, exr)
	}

	// Unobserved
	if gu, exu := OriginGroup(nil); gu != OriginUnobserved || exu {
		t.Fatalf("nil multiaddr = (%q, %v), want (unobserved, false)", gu, exu)
	}

	// Bootstrap exempts public IPv4
	if _, exb := OriginGroupFromAddrs([]ma.Multiaddr{a4}, true); !exb {
		t.Fatal("bootstrap peer must be exempt")
	}
	// IPv4 from net.IP sanity
	if gIP, exIP := OriginGroupFromIP(net.ParseIP("203.0.113.55")); gIP != "ipv4:203.0.0.0/16" || exIP {
		t.Fatalf("OriginGroupFromIP = (%q, %v)", gIP, exIP)
	}
}

func TestPeerDBTwoTierEvictionSeedsAndBackoff(t *testing.T) {
	t.Parallel()
	eng := storage.NewMemEngine()
	defer eng.Close()

	baseNow := time.Unix(1_700_200_000, 0).UTC()
	clk := common.NewMockClock(baseNow)

	// Cap at 4 records to exercise both eviction tiers deterministically
	db, err := NewPeerDB(PeerDBConfig{
		Engine:     eng,
		Clock:      clk,
		MaxRecords: 4,
	})
	if err != nil {
		t.Fatalf("NewPeerDB: %v", err)
	}
	defer db.Close()

	pEst1 := mustPeerID(t)
	pEst2 := mustPeerID(t)
	pNewOld := mustPeerID(t)
	pNewYoung := mustPeerID(t)
	pIncoming := mustPeerID(t)

	// Insert 2 established (>=24h) peers + 2 newcomers (<24h)
	_, _, err = db.UpsertAt(pEst1, []string{"/ip4/198.51.1.1/tcp/35995"}, "ipv4:198.51.0.0/16",
		baseNow.Add(-48*time.Hour), baseNow.Add(-10*time.Hour))
	if err != nil {
		t.Fatal(err)
	}
	_, _, err = db.UpsertAt(pEst2, []string{"/ip4/198.51.1.2/tcp/35995"}, "ipv4:198.51.0.0/16",
		baseNow.Add(-36*time.Hour), baseNow.Add(-5*time.Hour))
	if err != nil {
		t.Fatal(err)
	}
	_, _, err = db.UpsertAt(pNewOld, []string{"/ip4/203.0.1.1/tcp/35995"}, "ipv4:203.0.0.0/16",
		baseNow.Add(-12*time.Hour), baseNow.Add(-2*time.Hour))
	if err != nil {
		t.Fatal(err)
	}
	_, _, err = db.UpsertAt(pNewYoung, []string{"/ip4/203.0.1.2/tcp/35995"}, "ipv4:203.0.0.0/16",
		baseNow.Add(-1*time.Hour), baseNow.Add(-10*time.Minute))
	if err != nil {
		t.Fatal(err)
	}

	// Tier 1: Adding 5th peer MUST evict pNewYoung (youngest newcomer <24h), NEVER an established peer!
	evicted, didEvict, err := db.Upsert(pIncoming, []string{"/ip4/192.0.2.1/tcp/35995"}, "ipv4:192.0.0.0/16")
	if err != nil {
		t.Fatal(err)
	}
	if !didEvict || evicted != pNewYoung {
		t.Fatalf("Tier 1 eviction = (%v, %v), want (true, %s)", didEvict, evicted, pNewYoung)
	}
	if _, ok := db.Get(pEst1); !ok {
		t.Fatal("established peer pEst1 must not be evicted while newcomers exist")
	}

	// Tier 2: Advance clock 30h so ALL 4 stored peers are established (>=24h).
	// Origins currently:
	//   ipv4:198.51.0.0/16 -> pEst1 (lastSeen -10h), pEst2 (lastSeen -5h)  [count=2, LARGEST]
	//   ipv4:203.0.0.0/16  -> pNewOld (lastSeen -2h)                       [count=1]
	//   ipv4:192.0.0.0/16  -> pIncoming (lastSeen 0h)                      [count=1]
	// Even if we make pNewOld have an even older lastSeen than pEst1, largest origin group wins!
	_, _, err = db.UpsertAt(pNewOld, []string{"/ip4/203.0.1.1/tcp/35995"}, "ipv4:203.0.0.0/16",
		baseNow.Add(-12*time.Hour), baseNow.Add(-40*time.Hour))
	if err != nil {
		t.Fatal(err)
	}
	clk.Advance(30 * time.Hour)

	pExtra := mustPeerID(t)
	evicted2, didEvict2, err := db.Upsert(pExtra, []string{"/ip4/198.18.0.1/tcp/35995"}, "ipv4:198.18.0.0/16")
	if err != nil {
		t.Fatal(err)
	}
	if !didEvict2 || evicted2 != pEst1 {
		t.Fatalf("Tier 2 eviction = (%v, %v), want (true, %s [oldest-seen in largest origin group])", didEvict2, evicted2, pEst1)
	}

	// Verify round-robin Seeds across distinct origins
	seeds := db.Seeds(4)
	if len(seeds) != 4 {
		t.Fatalf("Seeds(4) returned %d, want 4", len(seeds))
	}
	seenOrigins := make(map[string]int)
	for _, s := range seeds {
		seenOrigins[s.Record.Origin]++
	}
	if len(seenOrigins) != 4 {
		t.Fatalf("expected 4 distinct origins in round-robin seeds, got %v", seenOrigins)
	}

	// Verify failCount cap at 16 and persistence reload across restart
	for i := 0; i < 20; i++ {
		fc, err := db.RecordDialFailure(pExtra)
		if err != nil {
			t.Fatal(err)
		}
		if fc > PeerDBMaxFailCount {
			t.Fatalf("failCount exceeded cap: %d > %d", fc, PeerDBMaxFailCount)
		}
	}
	reloaded, err := NewPeerDB(PeerDBConfig{Engine: eng, Clock: clk, MaxRecords: 4})
	if err != nil {
		t.Fatalf("reload PeerDB: %v", err)
	}
	defer reloaded.Close()
	rec, ok := reloaded.Get(pExtra)
	if !ok || rec.FailCount != PeerDBMaxFailCount || rec.Version != PeerDBSchemaVersion {
		t.Fatalf("reloaded record mismatch: ok=%v rec=%+v", ok, rec)
	}

	// Verify DialBackoff bounds [5s..5m] ±30%
	if got := DialBackoff(0, 0); got != 0 {
		t.Fatalf("DialBackoff(0) = %v, want 0", got)
	}
	if got := DialBackoff(1, 0); got != 5*time.Second {
		t.Fatalf("DialBackoff(1, 0) = %v, want 5s", got)
	}
	if got := DialBackoff(1, -1); got != 3500*time.Millisecond {
		t.Fatalf("DialBackoff(1, -1) = %v, want 3.5s", got)
	}
	if got := DialBackoff(1, +1); got != 6500*time.Millisecond {
		t.Fatalf("DialBackoff(1, +1) = %v, want 6.5s", got)
	}
	if got := DialBackoff(16, 0); got != 5*time.Minute {
		t.Fatalf("DialBackoff(16, 0) = %v, want 5m", got)
	}
	if got := DialBackoff(16, +1); got != 390*time.Second {
		t.Fatalf("DialBackoff(16, +1) = %v, want 390s (5m + 30%%)", got)
	}

	// Verify exact 24h tenure boundary: age == 24h-1s is newcomer, age == 24h is established!
	bNow := time.Unix(1_700_500_000, 0).UTC()
	bDB, err := NewPeerDB(PeerDBConfig{Clock: common.NewMockClock(bNow), MaxRecords: 2})
	if err != nil {
		t.Fatal(err)
	}
	defer bDB.Close()
	pBoundaryEst := mustPeerID(t)
	pBoundaryNew := mustPeerID(t)
	_, _, _ = bDB.UpsertAt(pBoundaryEst, []string{"/ip4/198.51.1.1/tcp/35995"}, "ipv4:198.51.0.0/16",
		bNow.Add(-24*time.Hour), bNow.Add(-24*time.Hour))
	_, _, _ = bDB.UpsertAt(pBoundaryNew, []string{"/ip4/203.0.1.1/tcp/35995"}, "ipv4:203.0.0.0/16",
		bNow.Add(-24*time.Hour+time.Second), bNow)
	if v, ok := bDB.SelectEvictionVictim(bNow); !ok || v != pBoundaryNew {
		t.Fatalf("24h boundary victim = (%v, %v), want newcomer %s", ok, v, pBoundaryNew)
	}
	// Verify stream frame cap refuses >2,057B pre-handshake and >10MiB post-handshake
	var frameBuf bytes.Buffer
	if err := WriteStreamFrame(&frameBuf, p2p.Msg{Code: 0x00, Payload: make([]byte, HandshakePayloadCap+1)}, HandshakePayloadCap); !errors.Is(err, ErrStreamPayloadCap) {
		t.Fatalf("expected ErrStreamPayloadCap on oversized pre-handshake write, got %v", err)
	}
	hdr := []byte{0, 0, 0, 0x10, 0, 0, 0x08, 0x0a} // len = 2058 > 2057
	if _, err := ReadStreamFrame(bytes.NewReader(hdr), HandshakePayloadCap); !errors.Is(err, ErrStreamPayloadCap) {
		t.Fatalf("expected ErrStreamPayloadCap on oversized pre-handshake read, got %v", err)
	}
}

func TestLibp2pServerTwoNodeExchangeProtectionAndOriginCap(t *testing.T) {
	t.Parallel()
	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()

	keyA := mustKey(t)
	keyB := mustKey(t)

	gotOnB := make(chan p2p.Msg, 2)
	gotOnA := make(chan p2p.Msg, 2)

	largePayload := bytes.Repeat([]byte{0x5a}, 150*1024)

	protoA := p2p.Protocol{
		Name:    "eth",
		Version: 61,
		Length:  9,
		Run: func(peer p2p.Peer, rw p2p.MsgReadWriter) error {
			if err := p2p.Send(rw, 0x10, []byte{0xc1, 0x3d}); err != nil {
				return err
			}
			m1, err := rw.ReadMsg()
			if err != nil {
				return err
			}
			gotOnA <- m1
			if err := p2p.Send(rw, 0x16, largePayload); err != nil {
				return err
			}
			_, err = rw.ReadMsg()
			return err
		},
	}
	protoB := p2p.Protocol{
		Name:    "eth",
		Version: 61,
		Length:  9,
		Run: func(peer p2p.Peer, rw p2p.MsgReadWriter) error {
			m1, err := rw.ReadMsg()
			if err != nil {
				return err
			}
			if peer.Legacy() {
				t.Errorf("Legacy() = true, want false")
			}
			gotOnB <- m1
			if err := p2p.Send(rw, 0x11, []byte{0xc1, 0x77}); err != nil {
				return err
			}
			m2, err := rw.ReadMsg()
			if err != nil {
				return err
			}
			gotOnB <- m2
			_, err = rw.ReadMsg()
			return err
		},
	}

	// Include a legacy "enode://..." entry in BootstrapPeers — must warn & skip cleanly without aborting Start!
	srvA, err := NewServer(ServerConfig{
		Key:            keyA,
		Name:           "lp2p-a",
		ListenAddr:     "127.0.0.1:0",
		Protocols:      []p2p.Protocol{protoA},
		BootstrapPeers: []string{p2p.DefaultSeeders[0]},
	})
	if err != nil {
		t.Fatal(err)
	}
	srvB, err := NewServer(ServerConfig{
		Key:                      keyB,
		Name:                     "lp2p-b",
		ListenAddr:               "127.0.0.1:0",
		Protocols:                []p2p.Protocol{protoB},
		MaxPeers:                 6,
		MinConnectedPeers:        2, // maxInbound=4, maxInboundPerOrigin=max(4/4, 2)=2
		EnforceLoopbackOriginCap: true,
	})
	if err != nil {
		t.Fatal(err)
	}

	if err := srvA.Start(ctx); err != nil {
		t.Fatalf("srvA.Start: %v", err)
	}
	defer srvA.Stop()
	if err := srvB.Start(ctx); err != nil {
		t.Fatalf("srvB.Start: %v", err)
	}
	defer srvB.Stop()

	// Verify secp256k1 identity multihash round-trip: NodeIDFromPeerID(host.ID()) == key.NodeID()
	extractedA, err := NodeIDFromPeerID(srvA.PeerID())
	if err != nil {
		t.Fatalf("NodeIDFromPeerID(A): %v", err)
	}
	if extractedA != keyA.NodeID() {
		t.Fatalf("extracted NodeID mismatch")
	}

	// Legacy enode:// in AddPeer returns ErrLegacyEnodeSkipped
	if err := srvA.AddPeer(p2p.DefaultSeeders[0]); !errors.Is(err, ErrLegacyEnodeSkipped) {
		t.Fatalf("AddPeer(enode://) = %v, want ErrLegacyEnodeSkipped", err)
	}

	// Connect A -> B over /znn/eth/1
	if err := srvA.AddPeer(srvB.ListenAddr()); err != nil {
		t.Fatalf("srvA.AddPeer(B): %v", err)
	}

	select {
	case m := <-gotOnB:
		if m.Code != 0x10 || !bytes.Equal(m.Payload, []byte{0xc1, 0x3d}) {
			t.Fatalf("unexpected first msg on B: %+v", m)
		}
	case <-time.After(5 * time.Second):
		t.Fatal("timed out waiting for StatusMsg on B")
	}
	select {
	case m := <-gotOnA:
		if m.Code != 0x11 || !bytes.Equal(m.Payload, []byte{0xc1, 0x77}) {
			t.Fatalf("unexpected msg on A: %+v", m)
		}
	case <-time.After(5 * time.Second):
		t.Fatal("timed out waiting for reply on A")
	}
	select {
	case m := <-gotOnB:
		if m.Code != 0x16 || !bytes.Equal(m.Payload, largePayload) {
			t.Fatalf("unexpected 150KiB msg on B: code=0x%x len=%d", m.Code, len(m.Payload))
		}
	case <-time.After(5 * time.Second):
		t.Fatal("timed out waiting for 150KiB msg on B")
	}

	// Verify stream protection tag "zenon-peer" is active on both sides
	if !srvB.Host().ConnManager().IsProtected(srvA.PeerID(), PeerProtectionTag) {
		t.Fatal("expected peer A to be protected under zenon-peer on B")
	}

	// Test inbound per-origin cap (maxInboundPerOrigin = 2 on B):
	// Peer C (2nd inbound from ipv4:127.0.0.0/16) MUST succeed;
	// Peer D (3rd inbound from ipv4:127.0.0.0/16) MUST be rejected!
	holdProto := p2p.Protocol{
		Name:    "eth",
		Version: 61,
		Length:  9,
		Run: func(peer p2p.Peer, rw p2p.MsgReadWriter) error {
			_, err := rw.ReadMsg()
			return err
		},
	}
	srvC, err := NewServer(ServerConfig{
		Key:        mustKey(t),
		Name:       "lp2p-c",
		ListenAddr: "127.0.0.1:0",
		Protocols:  []p2p.Protocol{holdProto},
		DisableDHT: true,
	})
	if err != nil {
		t.Fatal(err)
	}
	srvD, err := NewServer(ServerConfig{
		Key:        mustKey(t),
		Name:       "lp2p-d",
		ListenAddr: "127.0.0.1:0",
		Protocols:  []p2p.Protocol{holdProto},
		DisableDHT: true,
	})
	if err != nil {
		t.Fatal(err)
	}
	if err := srvC.Start(ctx); err != nil {
		t.Fatal(err)
	}
	defer srvC.Stop()
	if err := srvD.Start(ctx); err != nil {
		t.Fatal(err)
	}
	defer srvD.Stop()

	if err := srvC.AddPeer(srvB.ListenAddr()); err != nil {
		t.Fatal(err)
	}
	deadline := time.Now().Add(5 * time.Second)
	for srvB.PeerCount() < 2 && time.Now().Before(deadline) {
		time.Sleep(15 * time.Millisecond)
	}
	if srvB.PeerCount() != 2 {
		t.Fatalf("expected B to accept 2nd peer C, got PeerCount=%d", srvB.PeerCount())
	}

	// 3rd inbound peer D from same /16 origin must be refused by per-origin cap (=2)
	if err := srvD.AddPeer(srvB.ListenAddr()); err != nil {
		t.Fatal(err)
	}
	time.Sleep(300 * time.Millisecond)
	if srvB.PeerCount() != 2 {
		t.Fatalf("per-origin cap failed: B accepted 3rd peer from same origin (PeerCount=%d)", srvB.PeerCount())
	}

	// Disconnect A and verify "zenon-peer" protection is cleared on B!
	if err := srvA.Stop(); err != nil {
		t.Fatal(err)
	}
	deadline = time.Now().Add(5 * time.Second)
	for srvB.Host().ConnManager().IsProtected(srvA.PeerID(), PeerProtectionTag) && time.Now().Before(deadline) {
		time.Sleep(15 * time.Millisecond)
	}
	if srvB.Host().ConnManager().IsProtected(srvA.PeerID(), PeerProtectionTag) {
		t.Fatal("expected zenon-peer protection to be cleared after peer A disconnected")
	}

	if err := srvC.Stop(); err != nil {
		t.Fatal(err)
	}
	if err := srvD.Stop(); err != nil {
		t.Fatal(err)
	}
	if err := srvB.Stop(); err != nil {
		t.Fatal(err)
	}
	// Idempotent Stop
	if err := srvB.Stop(); err != nil {
		t.Fatal(err)
	}
}

func TestLibp2pServerStopDoesNotStallBehindBlockedYamuxWrite(t *testing.T) {
	t.Parallel()
	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()

	keyA := mustKey(t)
	keyB := mustKey(t)

	// Node A connects and NEVER reads from rw, letting Yamux's 256KiB receive window fill up.
	holdA := make(chan struct{})
	protoA := p2p.Protocol{
		Name:    "eth",
		Version: 61,
		Length:  9,
		Run: func(peer p2p.Peer, rw p2p.MsgReadWriter) error {
			<-holdA
			return nil
		},
	}

	// Node B floods >1 MiB of 128KiB frames so writeLoop blocks inside stream.Write holding writeMu.
	writingStarted := make(chan struct{}, 1)
	protoB := p2p.Protocol{
		Name:    "eth",
		Version: 61,
		Length:  9,
		Run: func(peer p2p.Peer, rw p2p.MsgReadWriter) error {
			chunk := bytes.Repeat([]byte{0xee}, 128*1024)
			for i := 0; i < 16; i++ {
				if err := rw.WriteMsg(p2p.Msg{Code: 0x16, Payload: chunk}); err != nil {
					return err
				}
				if i == 0 {
					select {
					case writingStarted <- struct{}{}:
					default:
					}
				}
			}
			_, err := rw.ReadMsg()
			return err
		},
	}

	srvA, err := NewServer(ServerConfig{
		Key:        keyA,
		Name:       "stalled-reader",
		ListenAddr: "127.0.0.1:0",
		Protocols:  []p2p.Protocol{protoA},
		DisableDHT: true,
	})
	if err != nil {
		t.Fatal(err)
	}
	srvB, err := NewServer(ServerConfig{
		Key:        keyB,
		Name:       "fast-stopper",
		ListenAddr: "127.0.0.1:0",
		Protocols:  []p2p.Protocol{protoB},
		DisableDHT: true,
	})
	if err != nil {
		t.Fatal(err)
	}

	if err := srvA.Start(ctx); err != nil {
		t.Fatal(err)
	}
	defer func() {
		close(holdA)
		_ = srvA.Stop()
	}()
	if err := srvB.Start(ctx); err != nil {
		t.Fatal(err)
	}

	if err := srvA.AddPeer(srvB.ListenAddr()); err != nil {
		t.Fatal(err)
	}
	select {
	case <-writingStarted:
	case <-time.After(5 * time.Second):
		t.Fatal("timed out waiting for write flood to start")
	}
	// Allow Yamux stream window to saturate so writeLoop blocks holding writeMu.
	time.Sleep(100 * time.Millisecond)

	start := time.Now()
	if err := srvB.Stop(); err != nil {
		t.Fatalf("srvB.Stop: %v", err)
	}
	if elapsed := time.Since(start); elapsed > 2*time.Second {
		t.Fatalf("srvB.Stop stalled %v behind blocked Yamux write (want < 2s)", elapsed)
	}
}

func newRawSecp256k1Host(t *testing.T, k *p2p.PrivateKey) host.Host {
	t.Helper()
	lpKey, err := Secp256k1PrivKeyToLibp2p(k)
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
	h.SetStreamHandler(TieBreakProtocolID, func(st network.Stream) { _ = st.Reset() })
	t.Cleanup(func() { _ = h.Close() })
	return h
}

// newLegacyRawSecp256k1Host creates a raw secp256k1 libp2p host without
// TieBreakProtocolID, modeling reference go-zenon or pre-tie-breaker builds.
func newLegacyRawSecp256k1Host(t *testing.T, k *p2p.PrivateKey) host.Host {
	t.Helper()
	lpKey, err := Secp256k1PrivKeyToLibp2p(k)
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

func readDiscOrNextFromStream(t *testing.T, st network.Stream) p2p.DiscReason {
	t.Helper()
	_ = st.SetReadDeadline(time.Now().Add(2 * time.Second))
	msg, err := ReadStreamFrame(st, HandshakePayloadCap)
	if err != nil {
		t.Fatalf("ReadStreamFrame: %v", err)
	}
	if msg.Code == p2p.HandshakeMsgCode {
		msg, err = ReadStreamFrame(st, HandshakePayloadCap)
		if err != nil {
			t.Fatalf("ReadStreamFrame after HS: %v", err)
		}
	}
	if msg.Code != p2p.DiscMsgCode {
		t.Fatalf("expected DiscMsgCode (0x01), got 0x%x", msg.Code)
	}
	r, err := p2p.DecodeDiscReason(msg.Payload)
	if err != nil {
		t.Fatalf("DecodeDiscReason: %v", err)
	}
	return r
}

func TestLibp2pPreHandshakeInboundSemSingleSlotAndOriginGuard(t *testing.T) {
	t.Parallel()
	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()

	// Verify PeerIDFromNodeID <-> NodeIDFromPeerID round-trip
	rk := mustKey(t)
	pid, err := PeerIDFromNodeID(rk.NodeID())
	if err != nil {
		t.Fatalf("PeerIDFromNodeID: %v", err)
	}
	recovered, err := NodeIDFromPeerID(pid)
	if err != nil || recovered != rk.NodeID() {
		t.Fatalf("PeerIDFromNodeID round-trip mismatch: err=%v got=%v", err, recovered)
	}

	holdProto := p2p.Protocol{
		Name:    "eth",
		Version: 61,
		Length:  9,
		Run: func(peer p2p.Peer, rw p2p.MsgReadWriter) error {
			_, err := rw.ReadMsg()
			return err
		},
	}

	// MaxPeers=6, MinConnectedPeers=2 => maxInbound=4, maxInboundPerOrigin=2
	srvB, err := NewServer(ServerConfig{
		Key:                      mustKey(t),
		Name:                     "guard-target",
		ListenAddr:               "127.0.0.1:0",
		Protocols:                []p2p.Protocol{holdProto},
		MaxPeers:                 6,
		MinConnectedPeers:        2,
		EnforceLoopbackOriginCap: true,
		DisableDHT:               true,
	})
	if err != nil {
		t.Fatal(err)
	}
	if err := srvB.Start(ctx); err != nil {
		t.Fatal(err)
	}
	defer srvB.Stop()

	targetAI, err := peer.AddrInfoFromString(srvB.ListenAddr())
	if err != nil {
		t.Fatal(err)
	}

	// 1. Ed25519 (invalid identity) peer is rejected BEFORE acquiring inboundSem with DiscInvalidIdentity!
	edPriv, _, err := lp2pcrypto.GenerateEd25519Key(rand.Reader)
	if err != nil {
		t.Fatal(err)
	}
	edHost, err := golibp2p.New(
		golibp2p.Identity(edPriv),
		golibp2p.ListenAddrStrings("/ip4/127.0.0.1/tcp/0"),
		golibp2p.NoTransports,
		golibp2p.Transport(tcp.NewTCPTransport),
		golibp2p.Security(noise.ID, noise.New),
		golibp2p.Muxer("/yamux/1.0.0", yamux.DefaultTransport),
		golibp2p.DisableRelay(),
	)
	if err != nil {
		t.Fatal(err)
	}
	defer edHost.Close()
	if err := edHost.Connect(ctx, *targetAI); err != nil {
		t.Fatal(err)
	}
	edStream, err := edHost.NewStream(ctx, targetAI.ID, EthStreamProtocolID)
	if err != nil {
		t.Fatal(err)
	}
	if got := readDiscOrNextFromStream(t, edStream); got != p2p.DiscInvalidIdentity {
		t.Fatalf("Ed25519 stream DiscReason = %v, want %v", got, p2p.DiscInvalidIdentity)
	}
	_ = edStream.Reset()

	// 2. Single TCP+Noise peer opens 10 Yamux streams and stalls without sending ProtoHandshake:
	//    Stream 1 enters inFlightHandshakes (holding 1 inboundSem slot); streams 2..10 MUST be
	//    rejected immediately with DiscAlreadyConnected without consuming any extra inboundSem slots!
	attacker1 := newRawSecp256k1Host(t, mustKey(t))
	if err := attacker1.Connect(ctx, *targetAI); err != nil {
		t.Fatal(err)
	}
	stalled1, err := attacker1.NewStream(ctx, targetAI.ID, EthStreamProtocolID)
	if err != nil {
		t.Fatal(err)
	}
	defer stalled1.Reset()
	// Read server's outbound ProtoHandshake so go-libp2p lazy multistream flushes /znn/eth/1,
	// while never sending attacker1's own ProtoHandshake (stalling setupStream!).
	_ = stalled1.SetReadDeadline(time.Now().Add(2 * time.Second))
	if hsMsg, err := ReadStreamFrame(stalled1, HandshakePayloadCap); err != nil || hsMsg.Code != p2p.HandshakeMsgCode {
		t.Fatalf("stalled1 read server HS: msg=%+v err=%v", hsMsg, err)
	}

	for i := 0; i < 9; i++ {
		dupStream, err := attacker1.NewStream(ctx, targetAI.ID, EthStreamProtocolID)
		if err != nil {
			t.Fatalf("NewStream dup %d: %v", i, err)
		}
		if got := readDiscOrNextFromStream(t, dupStream); got != p2p.DiscAlreadyConnected {
			t.Fatalf("dup Yamux stream %d DiscReason = %v, want %v", i, got, p2p.DiscAlreadyConnected)
		}
		_ = dupStream.Reset()
	}
	if gotSlots := len(srvB.inboundSem); gotSlots != 1 {
		t.Fatalf("attacker holding %d inboundSem slots via 10 Yamux streams, want 1", gotSlots)
	}

	// 3. Second peer from 127.0.0.0/16 stalls its handshake (fills maxInboundPerOrigin == 2),
	//    and a 3rd peer from 127.0.0.0/16 MUST be rejected BEFORE inboundSem with DiscTooManyPeers!
	attacker2 := newRawSecp256k1Host(t, mustKey(t))
	if err := attacker2.Connect(ctx, *targetAI); err != nil {
		t.Fatal(err)
	}
	stalled2, err := attacker2.NewStream(ctx, targetAI.ID, EthStreamProtocolID)
	if err != nil {
		t.Fatal(err)
	}
	defer stalled2.Reset()
	_ = stalled2.SetReadDeadline(time.Now().Add(2 * time.Second))
	if hsMsg, err := ReadStreamFrame(stalled2, HandshakePayloadCap); err != nil || hsMsg.Code != p2p.HandshakeMsgCode {
		t.Fatalf("stalled2 read server HS: msg=%+v err=%v", hsMsg, err)
	}

	peer3 := newRawSecp256k1Host(t, mustKey(t))
	if err := peer3.Connect(ctx, *targetAI); err != nil {
		t.Fatal(err)
	}
	s3, err := peer3.NewStream(ctx, targetAI.ID, EthStreamProtocolID)
	if err != nil {
		t.Fatal(err)
	}
	defer s3.Reset()
	if got := readDiscOrNextFromStream(t, s3); got != p2p.DiscTooManyPeers {
		t.Fatalf("3rd peer from capped origin DiscReason = %v, want %v", got, p2p.DiscTooManyPeers)
	}
	if gotSlots := len(srvB.inboundSem); gotSlots != 2 {
		t.Fatalf("inboundSem len = %d, want 2 (3rd origin-capped stream must NOT acquire inboundSem)", gotSlots)
	}
}

func TestLibp2pPeerDBPreservesListenAddrsAgainstInboundEphemeralPort(t *testing.T) {
	t.Parallel()
	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()

	// 1. Direct PeerDB.Upsert check: nil or empty addrs on existing record preserves
	// existing.Addrs AND FailCount (an addressless refresh is not a dial confirmation, LUP-176).
	clk := common.NewMockClock(time.Unix(1_700_300_000, 0).UTC())
	db, err := NewPeerDB(PeerDBConfig{Clock: clk})
	if err != nil {
		t.Fatal(err)
	}
	defer db.Close()

	pid := mustPeerID(t)
	wantAddr := "/ip4/198.51.100.42/tcp/35995"
	if _, _, err := db.Upsert(pid, []string{wantAddr}, "ipv4:198.51.0.0/16"); err != nil {
		t.Fatal(err)
	}
	_, _ = db.RecordDialFailure(pid)
	clk.Advance(time.Minute)
	if _, _, err := db.Upsert(pid, nil, "ipv4:198.51.0.0/16"); err != nil {
		t.Fatal(err)
	}
	if _, _, err := db.Upsert(pid, []string{""}, "ipv4:198.51.0.0/16"); err != nil {
		t.Fatal(err)
	}
	rec, ok := db.Get(pid)
	if !ok || len(rec.Addrs) != 1 || rec.Addrs[0] != wantAddr || rec.FailCount != 1 {
		t.Fatalf("PeerDB.Upsert with empty addrs corrupted record: ok=%v rec=%+v", ok, rec)
	}
	if rec.LastSeen != clk.Now().Unix() {
		t.Fatalf("PeerDB.Upsert with empty addrs did not refresh LastSeen: got %d want %d", rec.LastSeen, clk.Now().Unix())
	}

	// 2. End-to-end server check: inbound peer does NOT poison PeerDB with ephemeral TCP client port!
	holdProto := p2p.Protocol{
		Name:    "eth",
		Version: 61,
		Length:  9,
		Run: func(peer p2p.Peer, rw p2p.MsgReadWriter) error {
			_, err := rw.ReadMsg()
			return err
		},
	}

	srvA, err := NewServer(ServerConfig{
		Key:        mustKey(t),
		ListenAddr: "127.0.0.1:0",
		Protocols:  []p2p.Protocol{holdProto},
		DisableDHT: true,
	})
	if err != nil {
		t.Fatal(err)
	}
	// srvB runs on a frozen MockClock so the dial cooldown recorded for C below
	// never expires: C can only reach B inbound, never via B's dial loop.
	// sessionsB reports each peer once B has finished admitting it and updating
	// its PeerDB.
	clkB := common.NewMockClock(time.Unix(1_700_300_000, 0).UTC())
	sessionsB := make(chan p2p.Peer, 16)
	srvB, err := NewServer(ServerConfig{
		Key:        mustKey(t),
		ListenAddr: "127.0.0.1:0",
		Protocols:  []p2p.Protocol{admissionProto(sessionsB)},
		DisableDHT: true,
		Clock:      clkB,
	})
	if err != nil {
		t.Fatal(err)
	}
	srvC, err := NewServer(ServerConfig{
		Key:        mustKey(t),
		ListenAddr: "127.0.0.1:0",
		Protocols:  []p2p.Protocol{holdProto},
		DisableDHT: true,
	})
	if err != nil {
		t.Fatal(err)
	}

	if err := srvA.Start(ctx); err != nil {
		t.Fatal(err)
	}
	defer srvA.Stop()
	if err := srvB.Start(ctx); err != nil {
		t.Fatal(err)
	}
	defer srvB.Stop()
	if err := srvC.Start(ctx); err != nil {
		t.Fatal(err)
	}
	defer srvC.Stop()

	// Pre-seed srvB's PeerDB with srvC's TRUE listen multiaddr (without /p2p/... suffix) + FailCount > 0
	cListenRaw := strings.Split(srvC.ListenAddr(), "/p2p/")[0]
	if _, _, err := srvB.PeerDB().Upsert(srvC.PeerID(), []string{cListenRaw}, "ipv4:127.0.0.0/16"); err != nil {
		t.Fatal(err)
	}
	srvB.recordPeerDialFailure(srvC.PeerID())
	clkB.Advance(time.Second) // < RandomDialBackoff(1) minimum (3.5s): cooldown still active

	// Unknown peer A dials B (inbound on B):
	// - A (outbound) MUST store B's real listen multiaddr in A's PeerDB
	// - B (inbound) MUST NOT insert A's ephemeral source port into B's PeerDB!
	if err := srvA.AddPeer(srvB.ListenAddr()); err != nil {
		t.Fatal(err)
	}
	// Known peer C dials B (inbound on B):
	// - B (inbound) updates C's LastSeen while PRESERVING C's real listen addr AND FailCount (LUP-176)!
	if err := srvC.AddPeer(srvB.ListenAddr()); err != nil {
		t.Fatal(err)
	}

	// Both sessions on B have started, so B's PeerDB bookkeeping for A and C is done.
	for id, p := range waitAdmittedAll(t, sessionsB, srvA.SelfID(), srvC.SelfID()) {
		if !p.Inbound() {
			t.Fatalf("setup: B admitted %s outbound, want inbound", id)
		}
	}
	if srvB.PeerCount() != 2 {
		t.Fatalf("expected 2 peers on srvB, got %d", srvB.PeerCount())
	}

	// A writes its record of B after its own admission, which B's session does
	// not order, so wait for it explicitly.
	bListenRaw := strings.Split(srvB.ListenAddr(), "/p2p/")[0]
	waitForPeerRecord(t, srvA.PeerDB(), srvB.PeerID(), func(r PeerRecord) bool {
		return len(r.Addrs) == 1 && r.Addrs[0] == bListenRaw
	})

	if _, existsAOnB := srvB.PeerDB().Get(srvA.PeerID()); existsAOnB {
		t.Fatal("inbound unknown peer A must NOT create an ephemeral-port or empty record in B's PeerDB")
	}

	wantLastSeen := clkB.Now().Unix()
	recCOnB, ok := srvB.PeerDB().Get(srvC.PeerID())
	if !ok || recCOnB.LastSeen != wantLastSeen || recCOnB.FailCount != 1 || len(recCOnB.Addrs) != 1 || recCOnB.Addrs[0] != cListenRaw {
		t.Fatalf("inbound known peer C record poisoned or not refreshed: ok=%v rec=%+v (want addr %q, FailCount 1, LastSeen %d)", ok, recCOnB, cListenRaw, wantLastSeen)
	}
}

func TestLibp2pDisconnectClosesUnderlyingNoiseConnection(t *testing.T) {
	t.Parallel()
	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()

	// Subprotocol immediately disconnects the peer with DiscUselessPeer
	uselessProto := p2p.Protocol{
		Name:    "eth",
		Version: 61,
		Length:  9,
		Run: func(peer p2p.Peer, rw p2p.MsgReadWriter) error {
			return p2p.DiscUselessPeer
		},
	}

	srvB, err := NewServer(ServerConfig{
		Key:        mustKey(t),
		ListenAddr: "127.0.0.1:0",
		Protocols:  []p2p.Protocol{uselessProto},
		DisableDHT: true,
	})
	if err != nil {
		t.Fatal(err)
	}
	if err := srvB.Start(ctx); err != nil {
		t.Fatal(err)
	}
	defer srvB.Stop()

	cliKey := mustKey(t)
	cliHost := newRawSecp256k1Host(t, cliKey)
	targetAI, err := peer.AddrInfoFromString(srvB.ListenAddr())
	if err != nil {
		t.Fatal(err)
	}
	if err := cliHost.Connect(ctx, *targetAI); err != nil {
		t.Fatal(err)
	}

	st, err := cliHost.NewStream(ctx, targetAI.ID, EthStreamProtocolID)
	if err != nil {
		t.Fatal(err)
	}
	hs := p2p.ProtoHandshake{
		Version:    p2p.BaseProtocolVersion,
		Name:       "bad-genesis-peer",
		Caps:       []p2p.Cap{{Name: "eth", Version: 61}},
		ListenPort: 35995,
		ID:         cliKey.NodeID(),
	}
	if err := WriteStreamFrame(st, p2p.Msg{
		Code:    p2p.HandshakeMsgCode,
		Payload: p2p.EncodeProtoHandshake(hs),
	}, HandshakePayloadCap); err != nil {
		t.Fatal(err)
	}
	_ = st.SetReadDeadline(time.Now().Add(2 * time.Second))
	_, _ = ReadStreamFrame(st, HandshakePayloadCap)
	// Drain any best-effort DiscMsgCode frame and reset client stream handle
	_, _ = ReadStreamFrame(st, HandshakePayloadCap)
	_ = st.Reset()

	// Verify srvB closed the underlying Noise+Yamux connection (ConnsToPeer == 0) AND
	// cliHost cannot reopen and handshake a /znn/eth/1 stream without re-dialing TCP+Noise!
	deadline := time.Now().Add(3 * time.Second)
	for (len(srvB.Host().Network().ConnsToPeer(cliHost.ID())) > 0 || srvB.PeerCount() > 0) && time.Now().Before(deadline) {
		time.Sleep(15 * time.Millisecond)
	}
	if got := len(srvB.Host().Network().ConnsToPeer(cliHost.ID())); got != 0 {
		t.Fatalf("expected srvB ConnsToPeer(cliHost) == 0 after Disconnect, got %d", got)
	}
	noDialCtx := network.WithNoDial(ctx, "verify-existing-conn-closed")
	if s2, err := cliHost.NewStream(noDialCtx, targetAI.ID, EthStreamProtocolID); err == nil {
		_ = s2.SetDeadline(time.Now().Add(time.Second))
		_ = WriteStreamFrame(s2, p2p.Msg{
			Code:    p2p.HandshakeMsgCode,
			Payload: p2p.EncodeProtoHandshake(hs),
		}, HandshakePayloadCap)
		_, readErr := ReadStreamFrame(s2, HandshakePayloadCap)
		_ = s2.Reset()
		if readErr == nil {
			t.Fatal("expected /znn/eth/1 reopen over closed Noise connection to fail")
		}
	}
}

func TestLibp2pMaintainPeersLoopBootstrapPeerDBAndDHT(t *testing.T) {
	t.Parallel()
	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()

	holdProto := p2p.Protocol{
		Name:    "eth",
		Version: 61,
		Length:  9,
		Run: func(peer p2p.Peer, rw p2p.MsgReadWriter) error {
			_, err := rw.ReadMsg()
			return err
		},
	}

	clk := common.NewMockClock(time.Unix(1_700_400_000, 0).UTC())

	// Reserve a deterministic port for srvBoot BEFORE starting srvBoot so srvClient's
	// initial dial fails and enters RandomDialBackoff(1) ([3.5s..6.5s]).
	ln, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		t.Fatal(err)
	}
	bootTCPPort := ln.Addr().(*net.TCPAddr).Port
	_ = ln.Close()

	keyBoot := mustKey(t)
	pidBoot, err := PeerIDFromNodeID(keyBoot.NodeID())
	if err != nil {
		t.Fatal(err)
	}
	bootMultiaddr := fmt.Sprintf("/ip4/127.0.0.1/tcp/%d/p2p/%s", bootTCPPort, pidBoot.String())

	// Also start a 2nd peer srvSeed and pre-populate it in srvClient's PeerDB Engine!
	srvSeed, err := NewServer(ServerConfig{
		Key:        mustKey(t),
		ListenAddr: "127.0.0.1:0",
		Protocols:  []p2p.Protocol{holdProto},
	})
	if err != nil {
		t.Fatal(err)
	}
	if err := srvSeed.Start(ctx); err != nil {
		t.Fatal(err)
	}
	defer srvSeed.Stop()

	srvClient, err := NewServer(ServerConfig{
		Key:               mustKey(t),
		ListenAddr:        "127.0.0.1:0",
		Protocols:         []p2p.Protocol{holdProto},
		BootstrapPeers:    []string{bootMultiaddr},
		MinConnectedPeers: 2,
		MaxPeers:          10,
		DialLoopInterval:  25 * time.Millisecond,
		Clock:             clk,
	})
	if err != nil {
		t.Fatal(err)
	}
	if err := srvClient.Start(ctx); err != nil {
		t.Fatal(err)
	}
	defer srvClient.Stop()

	// Wait for initial dial to offline bootMultiaddr to fail and populate dialCooldowns[pidBoot]
	deadline := time.Now().Add(2 * time.Second)
	for time.Now().Before(deadline) {
		srvClient.mu.RLock()
		_, hasCD := srvClient.dialCooldowns[pidBoot]
		_, busy := srvClient.dialingPeers[pidBoot]
		srvClient.mu.RUnlock()
		if hasCD && !busy {
			break
		}
		time.Sleep(10 * time.Millisecond)
	}

	// Bring srvBoot online on bootTCPPort WITHOUT advancing MockClock -> must respect RandomDialBackoff(1)!
	srvBoot, err := NewServer(ServerConfig{
		Key:        keyBoot,
		ListenAddr: fmt.Sprintf("127.0.0.1:%d", bootTCPPort),
		Protocols:  []p2p.Protocol{holdProto},
	})
	if err != nil {
		t.Fatal(err)
	}
	if err := srvBoot.Start(ctx); err != nil {
		t.Fatal(err)
	}
	defer srvBoot.Stop()

	time.Sleep(90 * time.Millisecond)
	if srvClient.PeerCount() != 0 {
		t.Fatalf("expected RandomDialBackoff cooldown to prevent immediate redial, got PeerCount=%d", srvClient.PeerCount())
	}

	// Insert srvSeed into srvClient.PeerDB() and advance MockClock 10s past RandomDialBackoff(1) (<= 6.5s):
	// maintainPeersLoop must dial BOTH srvBoot (bootstrapInfos) AND srvSeed (PeerDB.Seeds) to hit MinConnectedPeers=2!
	seedListenRaw := strings.Split(srvSeed.ListenAddr(), "/p2p/")[0]
	if _, _, err := srvClient.PeerDB().Upsert(srvSeed.PeerID(), []string{seedListenRaw}, "ipv4:127.0.0.0/16"); err != nil {
		t.Fatal(err)
	}
	clk.Advance(10 * time.Second)

	deadline = time.Now().Add(5 * time.Second)
	for srvClient.PeerCount() < 2 && time.Now().Before(deadline) {
		time.Sleep(20 * time.Millisecond)
	}
	if srvClient.PeerCount() != 2 {
		t.Fatalf("expected maintainPeersLoop to reach MinConnectedPeers=2, got PeerCount=%d", srvClient.PeerCount())
	}
}

// TestLibp2pDialHintsDialedButNotOriginCapExempt (LUP-179, #43): DialHints are dialed at
// Start like BootstrapPeers, but their peer IDs must never join the bootstrap exemption set,
// so inbound streams from them stay subject to maxInboundPerOrigin.
func TestLibp2pDialHintsDialedButNotOriginCapExempt(t *testing.T) {
	t.Parallel()
	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()

	holdProto := p2p.Protocol{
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

	keyLive := mustKey(t)
	srvLive, err := NewServer(ServerConfig{
		Key:        keyLive,
		Name:       "hint-live",
		ListenAddr: "127.0.0.1:0",
		Protocols:  []p2p.Protocol{holdProto},
		DisableDHT: true,
	})
	if err != nil {
		t.Fatal(err)
	}
	if err := srvLive.Start(ctx); err != nil {
		t.Fatal(err)
	}
	defer srvLive.Stop()

	// Unreachable endpoint (nothing listening) for the hint-only and bootstrap identities.
	ln, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		t.Fatal(err)
	}
	closedPort := ln.Addr().(*net.TCPAddr).Port
	_ = ln.Close()

	keyHint := mustKey(t)
	keyBoot := mustKey(t)
	pidLive, _ := PeerIDFromNodeID(keyLive.NodeID())
	pidHint, _ := PeerIDFromNodeID(keyHint.NodeID())
	pidBoot, _ := PeerIDFromNodeID(keyBoot.NodeID())

	srvB, err := NewServer(ServerConfig{
		Key:            mustKey(t),
		Name:           "hint-target",
		ListenAddr:     "127.0.0.1:0",
		Protocols:      []p2p.Protocol{holdProto},
		BootstrapPeers: []string{fmt.Sprintf("/ip4/127.0.0.1/tcp/%d/p2p/%s", closedPort, pidBoot)},
		DialHints: []string{
			srvLive.ListenAddr(),
			fmt.Sprintf("/ip4/127.0.0.1/tcp/%d/p2p/%s", closedPort, pidHint),
			p2p.DefaultSeeders[0], // legacy enode:// hint: warn & skip
			"not-a-multiaddr",     // invalid hint: warn & skip
		},
		// maxInbound = 4, maxInboundPerOrigin = 2
		MaxPeers:                 6,
		MinConnectedPeers:        2,
		EnforceLoopbackOriginCap: true,
		DisableDHT:               true,
		// Far beyond the assertion window: only Start can dial the hint below.
		DialLoopInterval: time.Hour,
	})
	if err != nil {
		t.Fatal(err)
	}
	if err := srvB.Start(ctx); err != nil {
		t.Fatal(err)
	}
	defer srvB.Stop()

	srvB.mu.RLock()
	_, liveExempt := srvB.bootstrapIDs[pidLive]
	_, hintExempt := srvB.bootstrapIDs[pidHint]
	_, bootExempt := srvB.bootstrapIDs[pidBoot]
	srvB.mu.RUnlock()
	if liveExempt || hintExempt {
		t.Fatalf("dial hint IDs joined the bootstrap exemption set (live=%v hint=%v)", liveExempt, hintExempt)
	}
	if !bootExempt {
		t.Fatal("configured bootstrap peer ID missing from the exemption set")
	}

	// 1. The reachable dial hint is dialed at Start (outbound from srvB).
	deadline := time.Now().Add(5 * time.Second)
	dialed := func() bool {
		peers := srvB.Peers()
		return len(peers) == 1 && peers[0].ID == keyLive.NodeID() && !peers[0].Inbound
	}
	for !dialed() && time.Now().Before(deadline) {
		time.Sleep(15 * time.Millisecond)
	}
	if !dialed() {
		t.Fatalf("srvB did not dial its dial hint at Start (peers=%+v)", srvB.Peers())
	}
	// The verified hint is dropped (PeerDB now records it); the unverified one remains.
	// The enode:// and invalid entries were never parsed as hints.
	if got := dialHintIDs(srvB); len(got) != 1 || got[0] != pidHint {
		t.Fatalf("remaining dial hints = %v, want only the unreachable hint %s", got, pidHint)
	}

	targetAI, err := peer.AddrInfoFromString(srvB.ListenAddr())
	if err != nil {
		t.Fatal(err)
	}

	// 2. Two stalled inbound handshakes fill the 127.0.0.0/16 origin group.
	for i := 0; i < 2; i++ {
		stallHost := newRawSecp256k1Host(t, mustKey(t))
		if err := stallHost.Connect(ctx, *targetAI); err != nil {
			t.Fatal(err)
		}
		stalled, err := stallHost.NewStream(ctx, targetAI.ID, EthStreamProtocolID)
		if err != nil {
			t.Fatal(err)
		}
		defer stalled.Reset()
		_ = stalled.SetReadDeadline(time.Now().Add(2 * time.Second))
		if hsMsg, err := ReadStreamFrame(stalled, HandshakePayloadCap); err != nil || hsMsg.Code != p2p.HandshakeMsgCode {
			t.Fatalf("stalled %d read server HS: msg=%+v err=%v", i, hsMsg, err)
		}
	}

	// 3. Inbound from the dial-hint identity is subject to the origin cap.
	hintHost := newRawSecp256k1Host(t, keyHint)
	if err := hintHost.Connect(ctx, *targetAI); err != nil {
		t.Fatal(err)
	}
	hintStream, err := hintHost.NewStream(ctx, targetAI.ID, EthStreamProtocolID)
	if err != nil {
		t.Fatal(err)
	}
	defer hintStream.Reset()
	if got := readDiscOrNextFromStream(t, hintStream); got != p2p.DiscTooManyPeers {
		t.Fatalf("dial-hint identity inbound DiscReason = %v, want %v (must not be origin-cap exempt)", got, p2p.DiscTooManyPeers)
	}

	// 4. Control: the configured bootstrap identity is still exempt and reaches the handshake.
	bootHost := newRawSecp256k1Host(t, keyBoot)
	if err := bootHost.Connect(ctx, *targetAI); err != nil {
		t.Fatal(err)
	}
	bootStream, err := bootHost.NewStream(ctx, targetAI.ID, EthStreamProtocolID)
	if err != nil {
		t.Fatal(err)
	}
	defer bootStream.Reset()
	_ = bootStream.SetReadDeadline(time.Now().Add(2 * time.Second))
	if hsMsg, err := ReadStreamFrame(bootStream, HandshakePayloadCap); err != nil || hsMsg.Code != p2p.HandshakeMsgCode {
		t.Fatalf("bootstrap identity inbound first frame: msg=%+v err=%v, want ProtoHandshake (exempt)", hsMsg, err)
	}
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

func startTestServer(ctx context.Context, t *testing.T, cfg ServerConfig) *Libp2pServer {
	t.Helper()
	if cfg.ListenAddr == "" {
		cfg.ListenAddr = "127.0.0.1:0"
	}
	if len(cfg.Protocols) == 0 {
		cfg.Protocols = []p2p.Protocol{holdingEthProtocol()}
	}
	srv, err := NewServer(cfg)
	if err != nil {
		t.Fatal(err)
	}
	if err := srv.Start(ctx); err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = srv.Stop() })
	return srv
}

func waitUntilWithin(t *testing.T, what string, timeout time.Duration, cond func() bool) {
	t.Helper()
	deadline := time.Now().Add(timeout)
	for !cond() && time.Now().Before(deadline) {
		time.Sleep(10 * time.Millisecond)
	}
	if !cond() {
		t.Fatalf("timed out waiting for %s", what)
	}
}

// closedLoopbackMultiaddr returns a /p2p/<pid> multiaddr on a loopback port nothing
// listens on. Should another process bind the port later, it still cannot authenticate
// as pid, so dials to the address keep failing.
func closedLoopbackMultiaddr(t *testing.T, pid peer.ID) string {
	t.Helper()
	ln, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		t.Fatal(err)
	}
	port := ln.Addr().(*net.TCPAddr).Port
	_ = ln.Close()
	return fmt.Sprintf("/ip4/127.0.0.1/tcp/%d/p2p/%s", port, pid)
}

func dialHintIDs(s *Libp2pServer) []peer.ID {
	s.mu.RLock()
	defer s.mu.RUnlock()
	out := make([]peer.ID, 0, len(s.dialHints))
	for _, hint := range s.dialHints {
		out = append(out, hint.info.ID)
	}
	return out
}

func isDialingOrConnected(s *Libp2pServer, pid peer.ID) bool {
	nodeID, err := NodeIDFromPeerID(pid)
	if err != nil {
		return false
	}
	s.mu.RLock()
	defer s.mu.RUnlock()
	_, dialing := s.dialingPeers[pid]
	_, connected := s.peers[nodeID]
	return dialing || connected
}

// firstInboundFrame dials target as identity k, opens /znn/eth/1 and returns the first
// frame target sends: a ProtoHandshake when the stream passed the inbound admission
// guards, or a Disc frame when it was rejected.
func firstInboundFrame(ctx context.Context, t *testing.T, k *p2p.PrivateKey, target peer.AddrInfo) p2p.Msg {
	t.Helper()
	h := newRawSecp256k1Host(t, k)
	if err := h.Connect(ctx, target); err != nil {
		t.Fatal(err)
	}
	st, err := h.NewStream(ctx, target.ID, EthStreamProtocolID)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = st.Reset() })
	_ = st.SetReadDeadline(time.Now().Add(3 * time.Second))
	msg, err := ReadStreamFrame(st, HandshakePayloadCap)
	if err != nil {
		t.Fatalf("ReadStreamFrame: %v", err)
	}
	return msg
}

// stallInboundHandshakes opens n inbound /znn/eth/1 streams to target from fresh
// identities that never answer the handshake, holding n in-flight origin slots.
func stallInboundHandshakes(ctx context.Context, t *testing.T, target peer.AddrInfo, n int) {
	t.Helper()
	for i := 0; i < n; i++ {
		if msg := firstInboundFrame(ctx, t, mustKey(t), target); msg.Code != p2p.HandshakeMsgCode {
			t.Fatalf("stalled handshake %d first frame code = 0x%x, want ProtoHandshake", i, msg.Code)
		}
	}
}

// TestLibp2pStaleBootstrapAddrMergedWithLiveHint (LUP-179 review): a configured bootstrap
// peer that moved, and was seen live at its new endpoint before cutover, must still be
// reached. Its stale configured address and its live hint address form ONE dial target,
// so the stale address cannot claim the per-ID dial slot and cooldown and hide the live
// one, and the identity keeps its configured origin-cap exemption.
func TestLibp2pStaleBootstrapAddrMergedWithLiveHint(t *testing.T) {
	t.Parallel()
	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()

	keyPeer := mustKey(t)
	srvPeer := startTestServer(ctx, t, ServerConfig{Key: keyPeer, Name: "moved-seeder", DisableDHT: true})
	pidPeer := srvPeer.PeerID()
	liveAddr := srvPeer.ListenAddr()

	srvB := startTestServer(ctx, t, ServerConfig{
		Key:            mustKey(t),
		Name:           "merge-target",
		BootstrapPeers: []string{closedLoopbackMultiaddr(t, pidPeer)}, // stale configured endpoint
		DialHints:      []string{liveAddr},                            // endpoint observed live at cutover
		// maxInbound = 4, maxInboundPerOrigin = 2
		MaxPeers:                 6,
		MinConnectedPeers:        2,
		EnforceLoopbackOriginCap: true,
		DisableDHT:               true,
		// Far beyond the assertion window: only Start's single merged dial can connect.
		DialLoopInterval: time.Hour,
	})

	srvB.mu.RLock()
	_, exempt := srvB.bootstrapIDs[pidPeer]
	srvB.mu.RUnlock()
	if !exempt {
		t.Fatal("configured bootstrap ID lost its origin-cap exemption when merged with a dial hint")
	}

	// 1. Start connects through the live endpoint despite the stale configured one.
	wantRemote := strings.Split(liveAddr, "/p2p/")[0]
	waitUntilWithin(t, "outbound connection to the moved bootstrap peer", 5*time.Second, func() bool {
		peers := srvB.Peers()
		return len(peers) == 1 && peers[0].ID == keyPeer.NodeID() && !peers[0].Inbound &&
			peers[0].RemoteAddr == wantRemote
	})

	// 2. Once it disconnects and the 127.0.0.0/16 origin group is full, a non-exempt
	//    identity is rejected while the configured bootstrap identity is still admitted.
	if err := srvPeer.Stop(); err != nil {
		t.Fatal(err)
	}
	waitUntilWithin(t, "moved bootstrap peer to disconnect", 5*time.Second, func() bool { return srvB.PeerCount() == 0 })
	targetAI, err := peer.AddrInfoFromString(srvB.ListenAddr())
	if err != nil {
		t.Fatal(err)
	}
	stallInboundHandshakes(ctx, t, *targetAI, 2)
	if msg := firstInboundFrame(ctx, t, mustKey(t), *targetAI); msg.Code != p2p.DiscMsgCode {
		t.Fatalf("control identity first frame code = 0x%x, want Disc (origin group full)", msg.Code)
	}
	if msg := firstInboundFrame(ctx, t, keyPeer, *targetAI); msg.Code != p2p.HandshakeMsgCode {
		t.Fatalf("configured bootstrap identity first frame code = 0x%x, want ProtoHandshake (exempt)", msg.Code)
	}
}

// TestLibp2pDialHintsBoundedExpiringAndShareBudgetWithPeerDB (LUP-179 review): Start dials
// at most the outbound target of hints, the maintain loop gives PeerDB seeds a share of
// its budget even when many dead hints are eligible, and hints stop being candidates once
// DialHintTTL expires.
func TestLibp2pDialHintsBoundedExpiringAndShareBudgetWithPeerDB(t *testing.T) {
	t.Parallel()
	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()

	clk := common.NewMockClock(time.Unix(1_700_500_000, 0).UTC())
	const nHints = 6
	var hints []string
	var hintIDs []peer.ID
	for i := 0; i < nHints; i++ {
		pid := mustPeerID(t)
		hintIDs = append(hintIDs, pid)
		hints = append(hints, closedLoopbackMultiaddr(t, pid))
	}

	srvB := startTestServer(ctx, t, ServerConfig{
		Key:               mustKey(t),
		Name:              "hint-budget",
		DialHints:         hints,
		MinConnectedPeers: 2,
		MaxPeers:          10,
		DialHintTTL:       time.Minute,
		DisableDHT:        true,
		Clock:             clk,
		// maintainPeersOnce is driven by hand below.
		DialLoopInterval: time.Hour,
	})

	// 1. Start dials only MinConnectedPeers hints (all launched before Start returns).
	waitUntilWithin(t, "startup hint dials to fail", 5*time.Second, func() bool {
		srvB.mu.RLock()
		defer srvB.mu.RUnlock()
		return len(srvB.dialingPeers) == 0
	})
	srvB.mu.RLock()
	startupDials := len(srvB.dialCooldowns)
	srvB.mu.RUnlock()
	if startupDials != 2 {
		t.Fatalf("Start dialed %d of %d dial hints, want 2 (bounded by MinConnectedPeers)", startupDials, nHints)
	}

	// 2. With every dead hint eligible, a live PeerDB seed still gets a maintain slot.
	srvSeed := startTestServer(ctx, t, ServerConfig{Key: mustKey(t), Name: "seed", DisableDHT: true})
	seedAddr := strings.Split(srvSeed.ListenAddr(), "/p2p/")[0]
	if _, _, err := srvB.PeerDB().Upsert(srvSeed.PeerID(), []string{seedAddr}, "ipv4:127.0.0.0/16"); err != nil {
		t.Fatal(err)
	}
	clk.Advance(10 * time.Second) // past RandomDialBackoff(1) <= 6.5s
	srvB.maintainPeersOnce(ctx)
	if !isDialingOrConnected(srvB, srvSeed.PeerID()) {
		t.Fatal("dead dial hints crowded the PeerDB seed out of the maintain budget")
	}
	waitUntilWithin(t, "PeerDB seed to connect", 5*time.Second, func() bool { return srvB.PeerCount() == 1 })
	if got := dialHintIDs(srvB); len(got) != nHints {
		t.Fatalf("unverified dial hints = %d before TTL, want %d", len(got), nHints)
	}

	// 3. After DialHintTTL the hints are pruned and no longer dialed. Their temporary
	//    peerstore addresses (go-libp2p TempAddrTTL) are cleared as if that TTL had lapsed.
	waitUntilWithin(t, "hint dials to settle", 5*time.Second, func() bool {
		srvB.mu.RLock()
		defer srvB.mu.RUnlock()
		return len(srvB.dialingPeers) == 0
	})
	for _, pid := range hintIDs {
		srvB.Host().Peerstore().ClearAddrs(pid)
	}
	clk.Advance(time.Minute)
	srvB.maintainPeersOnce(ctx)
	if got := dialHintIDs(srvB); len(got) != 0 {
		t.Fatalf("dial hints after TTL = %v, want none", got)
	}
	for _, pid := range hintIDs {
		if isDialingOrConnected(srvB, pid) {
			t.Fatalf("expired dial hint %s was dialed", pid)
		}
	}
}

// TestLibp2pMaintainRetriesDelayedHintDespiteInboundOccupancy (LUP-179 review): as in
// upstream go-zenon's outboundDeficit, inbound peers do not count toward
// MinConnectedPeers, so a cutover peer that comes up late is still retried while inbound
// peers alone already meet MinConnectedPeers and outbound slots are free.
func TestLibp2pMaintainRetriesDelayedHintDespiteInboundOccupancy(t *testing.T) {
	t.Parallel()
	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()

	clk := common.NewMockClock(time.Unix(1_700_600_000, 0).UTC())

	// Hold the delayed peer's endpoint, so the hint is known before the peer runs
	// and dials to it fail fast.
	delayedListen, _, releaseEndpoint := heldLoopbackEndpoint(t)
	keyDelayed := mustKey(t)
	pidDelayed, err := PeerIDFromNodeID(keyDelayed.NodeID())
	if err != nil {
		t.Fatal(err)
	}
	_, delayedPort, _ := net.SplitHostPort(delayedListen)

	srvB := startTestServer(ctx, t, ServerConfig{
		Key:               mustKey(t),
		Name:              "inbound-full",
		DialHints:         []string{fmt.Sprintf("/ip4/127.0.0.1/tcp/%s/p2p/%s", delayedPort, pidDelayed)},
		MinConnectedPeers: 2,
		MaxPeers:          10,
		DisableDHT:        true,
		Clock:             clk,
		// maintainPeersOnce is driven by hand below. A running loop would also dial
		// the fillers from the peerstore while they connect, and the two crossing
		// eth streams could leave a filler outbound or disconnected.
		DialLoopInterval: time.Hour,
	})

	// 1. The startup dial fails and puts the hint into dial backoff.
	waitUntilWithin(t, "startup hint dial to fail", 5*time.Second, func() bool {
		srvB.mu.RLock()
		defer srvB.mu.RUnlock()
		_, cooling := srvB.dialCooldowns[pidDelayed]
		_, busy := srvB.dialingPeers[pidDelayed]
		return cooling && !busy
	})

	// 2. Two inbound peers alone meet MinConnectedPeers.
	for i := 0; i < 2; i++ {
		filler := startTestServer(ctx, t, ServerConfig{Key: mustKey(t), Name: fmt.Sprintf("filler-%d", i), DisableDHT: true})
		if err := filler.AddPeer(srvB.ListenAddr()); err != nil {
			t.Fatal(err)
		}
		want := i + 1
		waitUntilWithin(t, fmt.Sprintf("inbound filler %d", i), 5*time.Second, func() bool { return srvB.PeerCount() == want })
	}
	for _, pi := range srvB.Peers() {
		if !pi.Inbound {
			t.Fatalf("filler %x connected outbound, want inbound", pi.ID[:4])
		}
	}

	// 3. The delayed cutover peer comes up on its endpoint and the backoff elapses.
	releaseEndpoint()
	startTestServer(ctx, t, ServerConfig{Key: keyDelayed, Name: "delayed", ListenAddr: delayedListen, DisableDHT: true})
	clk.Advance(10 * time.Second) // past RandomDialBackoff(1) <= 6.5s
	srvB.maintainPeersOnce(ctx)

	waitUntilWithin(t, "maintain loop to dial the delayed cutover peer", 5*time.Second, func() bool {
		for _, pi := range srvB.Peers() {
			if pi.ID == keyDelayed.NodeID() && !pi.Inbound {
				return true
			}
		}
		return false
	})
}

// TestLibp2pOutboundDeficitMatchesUpstream ports upstream go-zenon's TestOutboundDeficit.
func TestLibp2pOutboundDeficitMatchesUpstream(t *testing.T) {
	t.Parallel()
	for _, tc := range []struct {
		maxPeers, minConnected int
		inbound, outbound      int
		want                   int
	}{
		{maxPeers: 60, minConnected: 16, inbound: 0, outbound: 0, want: 16},
		{maxPeers: 60, minConnected: 16, inbound: 16, outbound: 0, want: 16}, // inbound peers do not count
		{maxPeers: 60, minConnected: 16, inbound: 44, outbound: 10, want: 6},
		{maxPeers: 60, minConnected: 16, inbound: 44, outbound: 16, want: 0},
		{maxPeers: 60, minConnected: 16, inbound: 3, outbound: 20, want: 0},
		{maxPeers: 10, minConnected: 16, inbound: 5, outbound: 3, want: 2}, // limited to free slots
		{maxPeers: 10, minConnected: 16, inbound: 5, outbound: 5, want: 0},
		{maxPeers: 60, minConnected: 0, inbound: 5, outbound: 0, want: 0},
	} {
		s := &Libp2pServer{
			cfg:   ServerConfig{MaxPeers: tc.maxPeers, MinConnectedPeers: tc.minConnected},
			peers: make(map[p2p.NodeID]*libp2pPeer),
		}
		for i := 0; i < tc.inbound+tc.outbound; i++ {
			var id p2p.NodeID
			binary.BigEndian.PutUint32(id[:4], uint32(i+1))
			s.peers[id] = &libp2pPeer{inbound: i < tc.inbound}
		}
		if got := s.outboundDeficitLocked(); got != tc.want {
			t.Errorf("%+v: outboundDeficitLocked = %d", tc, got)
		}
	}
}

// TestBootstrapDialTargetsMergeAddrsPerPeerID: dial targets are one per peer ID. A
// configured peer's hint addresses come first, then its configured and PeerDB addresses;
// candidates that repeat an ID add addresses instead of being dropped.
func TestBootstrapDialTargetsMergeAddrsPerPeerID(t *testing.T) {
	t.Parallel()
	mustMA := func(s string) ma.Multiaddr {
		a, err := ma.NewMultiaddr(s)
		if err != nil {
			t.Fatal(err)
		}
		return a
	}
	pidA, pidB := mustPeerID(t), mustPeerID(t)
	stale := mustMA("/ip4/192.0.2.1/tcp/35995")
	stale2 := mustMA("/ip4/192.0.2.2/tcp/35995")
	live := mustMA("/ip4/198.51.100.7/tcp/40000")
	known := mustMA("/ip4/203.0.113.9/tcp/35995")
	other := mustMA("/ip4/198.51.100.8/tcp/35995")

	boot := mergeAddrInfosByID([]peer.AddrInfo{
		{ID: pidA, Addrs: []ma.Multiaddr{stale}},
		{ID: pidA, Addrs: []ma.Multiaddr{stale2, stale}},
	})
	if len(boot) != 1 || len(boot[0].Addrs) != 2 {
		t.Fatalf("mergeAddrInfosByID = %v, want one entry with 2 addrs", boot)
	}

	db, err := NewPeerDB(PeerDBConfig{})
	if err != nil {
		t.Fatal(err)
	}
	defer db.Close()
	if _, _, err := db.Upsert(pidA, []string{known.String()}, "ipv4:203.0.0.0/16"); err != nil {
		t.Fatal(err)
	}

	hints := []peer.AddrInfo{{ID: pidA, Addrs: []ma.Multiaddr{live}}, {ID: pidB, Addrs: []ma.Multiaddr{other}}}
	targets, hintOnly := bootstrapDialTargets(boot, hints, db)
	wantAddrs := []ma.Multiaddr{live, stale, stale2, known}
	if len(targets) != 1 || targets[0].ID != pidA || len(targets[0].Addrs) != len(wantAddrs) {
		t.Fatalf("targets = %v, want one %s target with %v", targets, pidA, wantAddrs)
	}
	for i, a := range wantAddrs {
		if !targets[0].Addrs[i].Equal(a) {
			t.Fatalf("target addr[%d] = %s, want %s", i, targets[0].Addrs[i], a)
		}
	}
	if len(hintOnly) != 1 || hintOnly[0].ID != pidB {
		t.Fatalf("hintOnly = %v, want only %s", hintOnly, pidB)
	}

	cands := newDialCandidates(mustPeerID(t))
	var tier []int
	tier = cands.add(tier, peer.AddrInfo{ID: pidB, Addrs: []ma.Multiaddr{other}})
	tier = cands.add(tier, peer.AddrInfo{ID: pidB, Addrs: []ma.Multiaddr{live, other}})
	tier = cands.add(tier, peer.AddrInfo{ID: pidA}) // no addresses: skipped
	if len(tier) != 1 || len(cands.infos[tier[0]].Addrs) != 2 {
		t.Fatalf("dialCandidates = %v (tier %v), want one %s candidate with 2 addrs", cands.infos, tier, pidB)
	}
}
