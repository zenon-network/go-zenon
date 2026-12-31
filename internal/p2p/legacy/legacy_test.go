package legacy

import (
	"bytes"
	"context"
	"encoding/binary"
	"errors"
	"fmt"
	"net"
	"sync"
	"testing"
	"time"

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

func TestNodeDBVersionBondEvictionAndExpiry(t *testing.T) {
	t.Parallel()
	eng := storage.NewMemEngine()
	defer eng.Close()

	clk := common.NewMockClock(time.Unix(1_700_000_000, 0).UTC())
	db, err := NewNodeDB(eng, clk)
	if err != nil {
		t.Fatalf("NewNodeDB: %v", err)
	}
	defer db.Close()

	// Verify "version" -> ZigZagVarint(4)
	verBytes, closer, err := eng.Get([]byte("version"))
	if err != nil {
		t.Fatalf("Get version: %v", err)
	}
	ver, n := binary.Varint(verBytes)
	_ = closer.Close()
	if n <= 0 || ver != NodeDBVersion {
		t.Fatalf("stored version = %d (n=%d), want %d", ver, n, NodeDBVersion)
	}

	seedKey := mustKey(t)
	peerKey := mustKey(t)
	failKey := mustKey(t)

	seedNode := &p2p.Enode{ID: seedKey.NodeID(), IP: net.IPv4(127, 0, 0, 1), TCP: 35995, UDP: 35995}
	peerNode := &p2p.Enode{ID: peerKey.NodeID(), IP: net.IPv4(127, 0, 0, 2), TCP: 35995, UDP: 35995}
	failNode := &p2p.Enode{ID: failKey.NodeID(), IP: net.IPv4(127, 0, 0, 3), TCP: 35995, UDP: 35995}

	if err := db.UpdateNode(seedNode); err != nil {
		t.Fatal(err)
	}
	if err := db.UpdateNode(peerNode); err != nil {
		t.Fatal(err)
	}
	if err := db.UpdateNode(failNode); err != nil {
		t.Fatal(err)
	}

	// Bond peerNode
	if db.HasBond(peerNode.ID, NodeDBExpiration) {
		t.Fatal("peerNode should not be bonded before UpdateLastPong")
	}
	if err := db.UpdateLastPong(peerNode.ID, clk.Now()); err != nil {
		t.Fatal(err)
	}
	if !db.HasBond(peerNode.ID, NodeDBExpiration) {
		t.Fatal("peerNode should be bonded after UpdateLastPong")
	}

	// Evict failNode at >= 5 consecutive findnode failures
	for i := 1; i <= 4; i++ {
		evicted, err := db.RecordFindFail(failNode.ID)
		if err != nil {
			t.Fatal(err)
		}
		if evicted {
			t.Fatalf("failNode evicted early on failure %d", i)
		}
		if got := db.FindFails(failNode.ID); got != i {
			t.Fatalf("FindFails = %d, want %d", got, i)
		}
	}
	evicted, err := db.RecordFindFail(failNode.ID)
	if err != nil {
		t.Fatal(err)
	}
	if !evicted {
		t.Fatal("failNode should be evicted on 5th failure")
	}
	if _, ok := db.Node(failNode.ID); ok {
		t.Fatal("failNode still present after eviction")
	}

	// Advance > 24h: bonded peerNode expires, unbonded seedNode is preserved!
	clk.Advance(25 * time.Hour)
	seedIDs := map[p2p.NodeID]struct{}{seedNode.ID: {}}
	expired, err := db.ExpireNodes(NodeDBExpiration, seedIDs)
	if err != nil {
		t.Fatal(err)
	}
	if expired != 1 {
		t.Fatalf("expired = %d, want 1", expired)
	}
	if _, ok := db.Node(peerNode.ID); ok {
		t.Fatal("expired peerNode should have been deleted")
	}
	if _, ok := db.Node(seedNode.ID); !ok {
		t.Fatal("unbonded seedNode must be preserved across 24h expiry")
	}
}

func TestDiscoveryV4LoopbackPingPongBondAndFindNode(t *testing.T) {
	t.Parallel()
	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()

	keyA := mustKey(t)
	keyB := mustKey(t)
	keyC := mustKey(t)

	discA, err := NewDiscoveryV4(DiscoveryV4Config{Key: keyA, ListenAddr: "127.0.0.1:0"})
	if err != nil {
		t.Fatalf("NewDiscoveryV4 A: %v", err)
	}
	defer discA.Stop()
	discB, err := NewDiscoveryV4(DiscoveryV4Config{Key: keyB, ListenAddr: "127.0.0.1:0"})
	if err != nil {
		t.Fatalf("NewDiscoveryV4 B: %v", err)
	}
	defer discB.Stop()

	// Seed B's routing table with 15 nodes (forces > 12 chunking across 2 neighbors packets!)
	cNode := &p2p.Enode{ID: keyC.NodeID(), IP: net.IPv4(127, 0, 0, 1), TCP: 35999, UDP: 35999}
	discB.AddNode(cNode)
	for i := 0; i < 14; i++ {
		k := mustKey(t)
		discB.AddNode(&p2p.Enode{ID: k.NodeID(), IP: net.IPv4(10, 0, 0, byte(i+1)), TCP: 35995, UDP: 35995})
	}

	if err := discA.Start(ctx); err != nil {
		t.Fatal(err)
	}
	if err := discB.Start(ctx); err != nil {
		t.Fatal(err)
	}

	// Verify raw unbonded findnode from A to B is IGNORED (requires prior ping->pong bond!)
	rawFind := encodeFindNodeRLP(findNodePacket{
		Target:     keyC.NodeID(),
		Expiration: uint64(time.Now().Add(DiscV4Expiration).Unix()),
	})
	rawPkt, _, err := EncodeDiscV4Packet(keyA, PacketFindNode, rawFind)
	if err != nil {
		t.Fatal(err)
	}
	// Send from a standalone UDP socket with keyA (never pinged B) -> must receive NO reply
	probeConn, err := net.ListenUDP("udp", &net.UDPAddr{IP: net.IPv4(127, 0, 0, 1), Port: 0})
	if err != nil {
		t.Fatal(err)
	}
	defer probeConn.Close()
	if _, err := probeConn.WriteToUDP(rawPkt, discB.LocalAddr()); err != nil {
		t.Fatal(err)
	}
	_ = probeConn.SetReadDeadline(time.Now().Add(150 * time.Millisecond))
	buf := make([]byte, 1500)
	if n, _, readErr := probeConn.ReadFromUDP(buf); readErr == nil {
		t.Fatalf("unbonded findnode unexpectedly received %d-byte reply", n)
	}

	// Verify MAC tamper rejection
	tampered := append([]byte(nil), rawPkt...)
	tampered[0] ^= 0xff
	if _, _, _, _, err := DecodeDiscV4Packet(tampered); !errors.Is(err, ErrDiscBadMAC) {
		t.Fatalf("expected ErrDiscBadMAC on tampered packet, got %v", err)
	}
	if _, _, _, _, err := DecodeDiscV4Packet(make([]byte, 97)); !errors.Is(err, ErrDiscPacketTooSmall) {
		t.Fatalf("expected ErrDiscPacketTooSmall, got %v", err)
	}
	if _, _, _, _, err := DecodeDiscV4Packet(make([]byte, 1281)); !errors.Is(err, ErrDiscPacketTooLarge) {
		t.Fatalf("expected ErrDiscPacketTooLarge, got %v", err)
	}

	// Now A pings B (B replies pong AND reciprocally pings A -> bidirectional bond established!)
	if err := discA.Ping(ctx, discB.SelfEnode()); err != nil {
		t.Fatalf("discA.Ping(B): %v", err)
	}
	// Wait briefly for B's reciprocal ping->pong to settle in B's nodeDB
	deadline := time.Now().Add(2 * time.Second)
	for !discB.db.HasBond(keyA.NodeID(), DiscV4BondExpiration) && time.Now().Before(deadline) {
		time.Sleep(10 * time.Millisecond)
	}
	if !discB.db.HasBond(keyA.NodeID(), DiscV4BondExpiration) {
		t.Fatal("B failed to record reciprocal bond for A")
	}

	// Bonded FindNode from A to B succeeds and returns all 15 neighbors across 2 datagrams (<=12/pkt)
	found, err := discA.FindNode(ctx, discB.SelfEnode(), keyC.NodeID())
	if err != nil {
		t.Fatalf("discA.FindNode(B): %v", err)
	}
	if len(found) < 15 {
		t.Fatalf("FindNode returned %d neighbors, want >= 15", len(found))
	}
	foundC := false
	for _, n := range found {
		if n.ID == keyC.NodeID() {
			foundC = true
			break
		}
	}
	if !foundC {
		t.Fatal("expected target node C in FindNode neighbors")
	}
}

func TestRLPxECIESHandshakeFramesAndPreHandshakeCap(t *testing.T) {
	t.Parallel()
	clientKey := mustKey(t)
	serverKey := mustKey(t)

	// 1. ECIES exact wire overhead (194 -> 307, 97 -> 210) & HMAC tamper check
	ct194, err := EncryptECIES(serverKey.PublicKey65(), make([]byte, authPlainLen))
	if err != nil {
		t.Fatalf("EncryptECIES 194: %v", err)
	}
	if len(ct194) != authWireLen {
		t.Fatalf("authMsg wire len = %d, want %d", len(ct194), authWireLen)
	}
	ct97, err := EncryptECIES(clientKey.PublicKey65(), make([]byte, authRespPlainLen))
	if err != nil {
		t.Fatalf("EncryptECIES 97: %v", err)
	}
	if len(ct97) != authRespWireLen {
		t.Fatalf("authResp wire len = %d, want %d", len(ct97), authRespWireLen)
	}
	badCT := append([]byte(nil), ct194...)
	badCT[len(badCT)-1] ^= 0x01
	srvScalar := serverKey.Bytes()
	if _, err := DecryptECIES(srvScalar, badCT); !errors.Is(err, ErrECIESBadMAC) {
		t.Fatalf("expected ErrECIESBadMAC, got %v", err)
	}

	// 2. Full RLPx handshake + Issue #108 2,057B pre-handshake cap + >64KiB doubling buffer
	cConn, sConn := net.Pipe()
	defer cConn.Close()
	defer sConn.Close()

	var (
		srvRC  *RLPxConn
		srvErr error
		wg     sync.WaitGroup
	)
	wg.Add(1)
	go func() {
		defer wg.Done()
		srvRC, srvErr = DoEncHandshakeServer(sConn, serverKey)
	}()

	cliRC, cliErr := DoEncHandshakeClient(cConn, clientKey, serverKey.NodeID())
	wg.Wait()
	if cliErr != nil {
		t.Fatalf("DoEncHandshakeClient: %v", cliErr)
	}
	if srvErr != nil {
		t.Fatalf("DoEncHandshakeServer: %v", srvErr)
	}
	if srvRC.RemoteID() != clientKey.NodeID() || cliRC.RemoteID() != serverKey.NodeID() {
		t.Fatalf("authenticated NodeID mismatch")
	}

	// Pre-handshake cap: client raises its OWN outbound limit to send an oversized 3,000B frame
	// while server is still in pre-handshake mode (2,057B cap) -> server MUST reject ErrRLPxFrameTooLarge
	// immediately after validating the 32B header without reading the body!
	cliRC.SetHandshakeComplete()
	bigPrePayload := bytes.Repeat([]byte{0x42}, 3000)
	writeDone := make(chan error, 1)
	go func() {
		writeDone <- cliRC.WriteMsg(p2p.Msg{Code: 0x00, Payload: bigPrePayload})
	}()
	_, err = srvRC.ReadMsg()
	_ = sConn.Close()
	<-writeDone
	if !errors.Is(err, ErrRLPxFrameTooLarge) {
		t.Fatalf("expected server to reject >2,057B pre-handshake frame with ErrRLPxFrameTooLarge, got %v", err)
	}

	// Fresh connection for normal handshake + post-handshake large payload (150 KiB > 64 KiB doubling buf)
	c2, s2 := net.Pipe()
	defer c2.Close()
	defer s2.Close()
	wg.Add(1)
	go func() {
		defer wg.Done()
		srvRC, srvErr = DoEncHandshakeServer(s2, serverKey)
	}()
	cliRC, cliErr = DoEncHandshakeClient(c2, clientKey, serverKey.NodeID())
	wg.Wait()
	if cliErr != nil || srvErr != nil {
		t.Fatalf("second handshake failed: cli=%v srv=%v", cliErr, srvErr)
	}

	// Exchange valid pre-handshake base handshake (<= 2,057B)
	hsPayload := p2p.EncodeProtoHandshake(p2p.ProtoHandshake{
		Version:    p2p.BaseProtocolVersion,
		Name:       "znn-test",
		Caps:       []p2p.Cap{{Name: "eth", Version: 61}},
		ListenPort: 35995,
		ID:         clientKey.NodeID(),
	})
	errCh := make(chan error, 1)
	go func() {
		errCh <- cliRC.WriteMsg(p2p.Msg{Code: p2p.HandshakeMsgCode, Payload: hsPayload})
	}()
	gotHS, err := srvRC.ReadMsg()
	if err != nil {
		t.Fatalf("srvRC.ReadMsg handshake: %v", err)
	}
	if err := <-errCh; err != nil {
		t.Fatalf("cliRC.WriteMsg handshake: %v", err)
	}
	if gotHS.Code != p2p.HandshakeMsgCode || !bytes.Equal(gotHS.Payload, hsPayload) {
		t.Fatalf("handshake payload mismatch")
	}

	// Lift limits on both sides and send a 150 KiB message exercising 64 KiB doubling buffer
	cliRC.SetHandshakeComplete()
	srvRC.SetHandshakeComplete()
	largePayload := bytes.Repeat([]byte{0xab}, 150*1024)
	go func() {
		errCh <- cliRC.WriteMsg(p2p.Msg{Code: 0x16, Payload: largePayload})
	}()
	gotLarge, err := srvRC.ReadMsg()
	if err != nil {
		t.Fatalf("srvRC.ReadMsg 150KiB: %v", err)
	}
	if err := <-errCh; err != nil {
		t.Fatalf("cliRC.WriteMsg 150KiB: %v", err)
	}
	if gotLarge.Code != 0x16 || !bytes.Equal(gotLarge.Payload, largePayload) {
		t.Fatalf("150KiB payload mismatch (len=%d)", len(gotLarge.Payload))
	}

	// Verify header MAC tamper is rejected BEFORE header decryption!
	c3, s3 := net.Pipe()
	defer c3.Close()
	defer s3.Close()
	wg.Add(1)
	go func() {
		defer wg.Done()
		srvRC, srvErr = DoEncHandshakeServer(s3, serverKey)
	}()
	cliRC, cliErr = DoEncHandshakeClient(c3, clientKey, serverKey.NodeID())
	wg.Wait()
	if cliErr != nil || srvErr != nil {
		t.Fatalf("third handshake failed: cli=%v srv=%v", cliErr, srvErr)
	}
	go func() {
		// Write 32 garbage bytes (corrupt header + headerMAC)
		_, _ = c3.Write(bytes.Repeat([]byte{0xde}, 32))
	}()
	if _, err := srvRC.ReadMsg(); !errors.Is(err, ErrRLPxBadHeaderMAC) {
		t.Fatalf("expected ErrRLPxBadHeaderMAC on corrupt header, got %v", err)
	}
}

func TestLegacyServerLoopbackTwoNodeSubprotocol(t *testing.T) {
	t.Parallel()
	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()

	keyA := mustKey(t)
	keyB := mustKey(t)

	gotOnB := make(chan p2p.Msg, 1)
	gotOnA := make(chan p2p.Msg, 1)

	protoA := p2p.Protocol{
		Name:    "eth",
		Version: 61,
		Length:  9,
		Run: func(peer p2p.Peer, rw p2p.MsgReadWriter) error {
			if err := p2p.Send(rw, 0x10, []byte{0xc1, 0x3d}); err != nil {
				return err
			}
			msg, err := rw.ReadMsg()
			if err != nil {
				return err
			}
			gotOnA <- msg
			// Keep session open until stopped
			_, err = rw.ReadMsg()
			return err
		},
	}
	protoB := p2p.Protocol{
		Name:    "eth",
		Version: 61,
		Length:  9,
		Run: func(peer p2p.Peer, rw p2p.MsgReadWriter) error {
			msg, err := rw.ReadMsg()
			if err != nil {
				return err
			}
			if !peer.Legacy() {
				t.Errorf("Legacy() = false, want true")
			}
			gotOnB <- msg
			if err := p2p.Send(rw, 0x11, []byte{0xc1, 0x42}); err != nil {
				return err
			}
			_, err = rw.ReadMsg()
			return err
		},
	}

	srvA, err := NewServer(ServerConfig{
		Key:        keyA,
		Name:       "node-a",
		ListenAddr: "127.0.0.1:0",
		Protocols:  []p2p.Protocol{protoA},
	})
	if err != nil {
		t.Fatal(err)
	}
	srvB, err := NewServer(ServerConfig{
		Key:        keyB,
		Name:       "node-b",
		ListenAddr: "127.0.0.1:0",
		Protocols:  []p2p.Protocol{protoB},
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

	if err := srvA.AddPeer(srvB.SelfEnode()); err != nil {
		t.Fatalf("srvA.AddPeer: %v", err)
	}

	select {
	case m := <-gotOnB:
		if m.Code != 0x10 || !bytes.Equal(m.Payload, []byte{0xc1, 0x3d}) {
			t.Fatalf("unexpected msg on B: %+v", m)
		}
	case <-time.After(5 * time.Second):
		t.Fatal("timed out waiting for msg on B")
	}

	select {
	case m := <-gotOnA:
		if m.Code != 0x11 || !bytes.Equal(m.Payload, []byte{0xc1, 0x42}) {
			t.Fatalf("unexpected msg on A: %+v", m)
		}
	case <-time.After(5 * time.Second):
		t.Fatal("timed out waiting for msg on A")
	}

	if srvA.PeerCount() != 1 || srvB.PeerCount() != 1 {
		t.Fatalf("peer counts = (%d, %d), want (1, 1)", srvA.PeerCount(), srvB.PeerCount())
	}
	peersA := srvA.Peers()
	if len(peersA) != 1 || peersA[0].ID != keyB.NodeID() || peersA[0].Name != "node-b" || peersA[0].Inbound {
		t.Fatalf("unexpected peersA: %+v", peersA)
	}

	if err := srvA.Stop(); err != nil {
		t.Fatalf("srvA.Stop: %v", err)
	}
	if err := srvB.Stop(); err != nil {
		t.Fatalf("srvB.Stop: %v", err)
	}
	// Idempotent Stop
	if err := srvA.Stop(); err != nil {
		t.Fatalf("second srvA.Stop: %v", err)
	}
}

func TestLegacyPeerDisconnectDoesNotStallBehindBlockedWrite(t *testing.T) {
	t.Parallel()
	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()

	clientKey := mustKey(t)
	serverKey := mustKey(t)

	cConn, sConn := net.Pipe()
	defer cConn.Close()
	defer sConn.Close()

	var (
		srvRC  *RLPxConn
		srvErr error
		wg     sync.WaitGroup
	)
	wg.Add(1)
	go func() {
		defer wg.Done()
		srvRC, srvErr = DoEncHandshakeServer(sConn, serverKey)
	}()
	cliRC, cliErr := DoEncHandshakeClient(cConn, clientKey, serverKey.NodeID())
	wg.Wait()
	if cliErr != nil || srvErr != nil || srvRC == nil {
		t.Fatalf("handshake failed: cli=%v srv=%v", cliErr, srvErr)
	}
	cliRC.SetHandshakeComplete()

	hs := p2p.ProtoHandshake{
		Version: p2p.BaseProtocolVersion,
		Name:    "stalled-remote",
		ID:      serverKey.NodeID(),
	}
	peer := newLegacyPeer(ctx, cliRC, hs, "pipe", false, nil)
	done := make(chan struct{})
	go func() {
		peer.run()
		close(done)
	}()

	// Queue a message while remote never reads from the unbuffered net.Pipe:
	// writeLoop acquires cliRC.writeMu and blocks on cConn.Write with a 20s deadline.
	if err := peer.WriteMsg(p2p.Msg{Code: 0x10, Payload: []byte{0xc1, 0x01}}); err != nil {
		t.Fatalf("peer.WriteMsg: %v", err)
	}
	time.Sleep(40 * time.Millisecond)

	start := time.Now()
	peer.Disconnect(p2p.DiscQuitting)
	select {
	case <-done:
	case <-time.After(2 * time.Second):
		t.Fatal("peer.Disconnect stalled behind blocked 20s writeLoop")
	}
	if elapsed := time.Since(start); elapsed > time.Second {
		t.Fatalf("stalled peer Disconnect took %v, want < 1s", elapsed)
	}
}

func freeTCPAddr(t *testing.T) string {
	t.Helper()
	ln, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		t.Fatalf("net.Listen: %v", err)
	}
	addr := ln.Addr().String()
	_ = ln.Close()
	return addr
}

func dialRawRLPxExpectDisc(t *testing.T, addr string, targetID p2p.NodeID) p2p.DiscReason {
	t.Helper()
	cliKey := mustKey(t)
	conn, err := net.DialTimeout("tcp", addr, 2*time.Second)
	if err != nil {
		t.Fatalf("Dial %s: %v", addr, err)
	}
	defer conn.Close()

	rc, err := DoEncHandshakeClient(conn, cliKey, targetID)
	if err != nil {
		t.Fatalf("DoEncHandshakeClient: %v", err)
	}
	defer rc.Close()

	hs := p2p.ProtoHandshake{
		Version:    p2p.BaseProtocolVersion,
		Name:       "raw-probe",
		Caps:       []p2p.Cap{{Name: "eth", Version: 61}},
		ListenPort: 35995,
		ID:         cliKey.NodeID(),
	}
	writeDone := make(chan error, 1)
	go func() {
		writeDone <- rc.WriteMsg(p2p.Msg{
			Code:    p2p.HandshakeMsgCode,
			Payload: p2p.EncodeProtoHandshake(hs),
		})
	}()
	first, err := rc.ReadMsg()
	<-writeDone
	if err != nil {
		t.Fatalf("ReadMsg first: %v", err)
	}
	if first.Code == p2p.DiscMsgCode {
		r, decErr := p2p.DecodeDiscReason(first.Payload)
		if decErr != nil {
			t.Fatalf("DecodeDiscReason: %v", decErr)
		}
		return r
	}
	second, err := rc.ReadMsg()
	if err != nil {
		t.Fatalf("ReadMsg disc: %v", err)
	}
	if second.Code != p2p.DiscMsgCode {
		t.Fatalf("expected DiscMsgCode (0x01), got code=0x%x", second.Code)
	}
	r, err := p2p.DecodeDiscReason(second.Payload)
	if err != nil {
		t.Fatalf("DecodeDiscReason: %v", err)
	}
	return r
}

func TestLegacyServerOutboundSlotReservationAndPerIPCap(t *testing.T) {
	t.Parallel()
	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()

	// Slot & backoff math checks
	if got := MaxLegacyInbound(8, 60); got != 52 {
		t.Fatalf("MaxLegacyInbound(8, 60) = %d, want 52", got)
	}
	if got := MaxLegacyInbound(8, 1); got != 1 {
		t.Fatalf("MaxLegacyInbound(8, 1) = %d, want 1", got)
	}
	if got := MaxLegacyInbound(8, 2); got != 1 {
		t.Fatalf("MaxLegacyInbound(8, 2) = %d, want 1", got)
	}
	if got := MaxLegacyInbound(2, 4); got != 2 {
		t.Fatalf("MaxLegacyInbound(2, 4) = %d, want 2", got)
	}
	wantBackoffs := []time.Duration{
		5 * time.Second,
		10 * time.Second,
		20 * time.Second,
		40 * time.Second,
		60 * time.Second,
		60 * time.Second,
	}
	for i, want := range wantBackoffs {
		if got := LegacyDialBackoff(i + 1); got != want {
			t.Fatalf("LegacyDialBackoff(%d) = %v, want %v", i+1, got, want)
		}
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

	// 1. Outbound slot reservation: MaxPeers=4, MinPeers=2 => maxInbound=2, 2 reserved outbound slots!
	srvTarget, err := NewServer(ServerConfig{
		Key:         mustKey(t),
		ListenAddr:  "127.0.0.1:0",
		Protocols:   []p2p.Protocol{holdProto},
		MinPeers:    2,
		MaxPeers:    4,
		NoDiscovery: true,
	})
	if err != nil {
		t.Fatal(err)
	}
	if err := srvTarget.Start(ctx); err != nil {
		t.Fatal(err)
	}
	defer srvTarget.Stop()

	newHelper := func() *LegacyServer {
		s, err := NewServer(ServerConfig{
			Key:         mustKey(t),
			ListenAddr:  "127.0.0.1:0",
			Protocols:   []p2p.Protocol{holdProto},
			NoDiscovery: true,
		})
		if err != nil {
			t.Fatal(err)
		}
		if err := s.Start(ctx); err != nil {
			t.Fatal(err)
		}
		t.Cleanup(func() { _ = s.Stop() })
		return s
	}

	in1 := newHelper()
	in2 := newHelper()
	if err := in1.AddPeer(srvTarget.SelfEnode()); err != nil {
		t.Fatal(err)
	}
	if err := in2.AddPeer(srvTarget.SelfEnode()); err != nil {
		t.Fatal(err)
	}
	deadline := time.Now().Add(5 * time.Second)
	for srvTarget.PeerCount() < 2 && time.Now().Before(deadline) {
		time.Sleep(15 * time.Millisecond)
	}
	if srvTarget.PeerCount() != 2 {
		t.Fatalf("expected 2 inbound peers on srvTarget, got %d", srvTarget.PeerCount())
	}

	// 3rd inbound connection must be rejected with DiscTooManyPeers because 2 slots are reserved for outbound!
	discReason := dialRawRLPxExpectDisc(t, srvTarget.ListenAddr(), srvTarget.SelfID())
	if discReason != p2p.DiscTooManyPeers {
		t.Fatalf("3rd inbound peer DiscReason = %v, want %v", discReason, p2p.DiscTooManyPeers)
	}

	// Outbound dial from srvTarget into reserved slot MUST succeed!
	outPeer := newHelper()
	if err := srvTarget.AddPeer(outPeer.SelfEnode()); err != nil {
		t.Fatal(err)
	}
	deadline = time.Now().Add(5 * time.Second)
	for srvTarget.PeerCount() < 3 && time.Now().Before(deadline) {
		time.Sleep(15 * time.Millisecond)
	}
	if srvTarget.PeerCount() != 3 {
		t.Fatalf("expected outbound peer to fill reserved slot (PeerCount=3), got %d", srvTarget.PeerCount())
	}

	// 2. Small MaxPeers=1 (without explicit MinPeers) still accepts 1 inbound peer!
	srvMax1, err := NewServer(ServerConfig{
		Key:         mustKey(t),
		ListenAddr:  "127.0.0.1:0",
		Protocols:   []p2p.Protocol{holdProto},
		MaxPeers:    1,
		NoDiscovery: true,
	})
	if err != nil {
		t.Fatal(err)
	}
	if err := srvMax1.Start(ctx); err != nil {
		t.Fatal(err)
	}
	defer srvMax1.Stop()

	inMax1 := newHelper()
	if err := inMax1.AddPeer(srvMax1.SelfEnode()); err != nil {
		t.Fatal(err)
	}
	deadline = time.Now().Add(5 * time.Second)
	for srvMax1.PeerCount() < 1 && time.Now().Before(deadline) {
		time.Sleep(15 * time.Millisecond)
	}
	if srvMax1.PeerCount() != 1 {
		t.Fatalf("MaxPeers=1 rejected first inbound peer (PeerCount=%d)", srvMax1.PeerCount())
	}

	// 3. Per-IP inbound cap (MaxInboundPerIP = 2 with EnforceLoopbackIPCap = true)
	srvIPCap, err := NewServer(ServerConfig{
		Key:                  mustKey(t),
		ListenAddr:           "127.0.0.1:0",
		Protocols:            []p2p.Protocol{holdProto},
		MinPeers:             2,
		MaxPeers:             10, // maxInbound = 8, so per-IP cap (2) triggers well before global maxInbound!
		MaxInboundPerIP:      2,
		EnforceLoopbackIPCap: true,
		NoDiscovery:          true,
	})
	if err != nil {
		t.Fatal(err)
	}
	if err := srvIPCap.Start(ctx); err != nil {
		t.Fatal(err)
	}
	defer srvIPCap.Stop()

	ipPeer1 := newHelper()
	ipPeer2 := newHelper()
	if err := ipPeer1.AddPeer(srvIPCap.SelfEnode()); err != nil {
		t.Fatal(err)
	}
	if err := ipPeer2.AddPeer(srvIPCap.SelfEnode()); err != nil {
		t.Fatal(err)
	}
	deadline = time.Now().Add(5 * time.Second)
	for srvIPCap.PeerCount() < 2 && time.Now().Before(deadline) {
		time.Sleep(15 * time.Millisecond)
	}
	if srvIPCap.PeerCount() != 2 {
		t.Fatalf("expected 2 inbound peers before MaxInboundPerIP cap, got %d", srvIPCap.PeerCount())
	}
	if got := dialRawRLPxExpectDisc(t, srvIPCap.ListenAddr(), srvIPCap.SelfID()); got != p2p.DiscTooManyPeers {
		t.Fatalf("3rd inbound from same IP DiscReason = %v, want %v", got, p2p.DiscTooManyPeers)
	}
}

func TestLegacyServerMaintainPeersLoopSeedCooldownAndDiscoveryLookup(t *testing.T) {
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

	// Part A: Disconnected seed re-dial with 5s..60s per-node cooldown backoff
	clk := common.NewMockClock(time.Unix(1_700_000_000, 0).UTC())
	seedKey := mustKey(t)
	seedAddr := freeTCPAddr(t)
	seedEnode := fmt.Sprintf("enode://%s@%s", seedKey.NodeID().Hex(), seedAddr)

	srvClient, err := NewServer(ServerConfig{
		Key:              mustKey(t),
		ListenAddr:       "127.0.0.1:0",
		Protocols:        []p2p.Protocol{holdProto},
		Seeders:          []string{seedEnode},
		MinPeers:         2,
		MaxPeers:         10,
		DialLoopInterval: 25 * time.Millisecond,
		NoDiscovery:      true,
		Clock:            clk,
	})
	if err != nil {
		t.Fatal(err)
	}
	if err := srvClient.Start(ctx); err != nil {
		t.Fatal(err)
	}
	defer srvClient.Stop()

	// Wait for initial dial to fail against offline seedAddr and record 5s cooldown
	deadline := time.Now().Add(2 * time.Second)
	for time.Now().Before(deadline) {
		srvClient.mu.RLock()
		_, hasBackoff := srvClient.dialState[seedKey.NodeID()]
		_, busy := srvClient.dialing[seedKey.NodeID()]
		srvClient.mu.RUnlock()
		if hasBackoff && !busy {
			break
		}
		time.Sleep(10 * time.Millisecond)
	}

	// Start seedSrv on seedAddr WITHOUT advancing MockClock -> must stay in 5s cooldown!
	seedSrv, err := NewServer(ServerConfig{
		Key:         seedKey,
		ListenAddr:  seedAddr,
		Protocols:   []p2p.Protocol{holdProto},
		NoDiscovery: true,
	})
	if err != nil {
		t.Fatal(err)
	}
	if err := seedSrv.Start(ctx); err != nil {
		t.Fatal(err)
	}
	defer seedSrv.Stop()

	time.Sleep(90 * time.Millisecond)
	if srvClient.PeerCount() != 0 {
		t.Fatalf("expected seed dial to respect 5s cooldown before MockClock advance, got PeerCount=%d", srvClient.PeerCount())
	}

	// Advance MockClock past 5s cooldown -> maintainPeersLoop re-dials seedSrv automatically!
	clk.Advance(6 * time.Second)
	deadline = time.Now().Add(5 * time.Second)
	for srvClient.PeerCount() < 1 && time.Now().Before(deadline) {
		time.Sleep(15 * time.Millisecond)
	}
	if srvClient.PeerCount() != 1 {
		t.Fatalf("expected maintainPeersLoop to reconnect seed after cooldown, got PeerCount=%d", srvClient.PeerCount())
	}

	// Part B: Discovery Lookup + NodeDB QuerySeeds when candidate seeds are scarce (< MinPeers)
	bootSrv, err := NewServer(ServerConfig{
		Key:        mustKey(t),
		ListenAddr: "127.0.0.1:0",
		Protocols:  []p2p.Protocol{holdProto},
	})
	if err != nil {
		t.Fatal(err)
	}
	if err := bootSrv.Start(ctx); err != nil {
		t.Fatal(err)
	}
	defer bootSrv.Stop()

	thirdSrv, err := NewServer(ServerConfig{
		Key:        mustKey(t),
		ListenAddr: "127.0.0.1:0",
		Protocols:  []p2p.Protocol{holdProto},
	})
	if err != nil {
		t.Fatal(err)
	}
	if err := thirdSrv.Start(ctx); err != nil {
		t.Fatal(err)
	}
	defer thirdSrv.Stop()

	// Bond thirdSrv with bootSrv's DiscoveryV4 table so bootSrv advertises thirdSrv in Neighbors
	bootEn, err := p2p.ParseEnode(bootSrv.SelfEnode())
	if err != nil {
		t.Fatal(err)
	}
	if err := thirdSrv.Discovery().Ping(ctx, bootEn); err != nil {
		t.Fatalf("thirdSrv.Discovery.Ping(bootSrv): %v", err)
	}
	deadline = time.Now().Add(2 * time.Second)
	for bootSrv.Discovery().TableSize() == 0 && time.Now().Before(deadline) {
		time.Sleep(10 * time.Millisecond)
	}

	// seekerSrv only knows bootSrv in Seeders, has MinPeers=2 -> must Lookup thirdSrv via DiscoveryV4 and dial it!
	seekerSrv, err := NewServer(ServerConfig{
		Key:              mustKey(t),
		ListenAddr:       "127.0.0.1:0",
		Protocols:        []p2p.Protocol{holdProto},
		Seeders:          []string{bootSrv.SelfEnode()},
		MinPeers:         2,
		MaxPeers:         10,
		DialLoopInterval: 40 * time.Millisecond,
	})
	if err != nil {
		t.Fatal(err)
	}
	if err := seekerSrv.Start(ctx); err != nil {
		t.Fatal(err)
	}
	defer seekerSrv.Stop()

	deadline = time.Now().Add(5 * time.Second)
	for seekerSrv.PeerCount() < 2 && time.Now().Before(deadline) {
		time.Sleep(25 * time.Millisecond)
	}
	if seekerSrv.PeerCount() < 2 {
		t.Fatalf("expected seekerSrv to discover & dial 2nd peer via maintainPeersLoop Lookup, got PeerCount=%d", seekerSrv.PeerCount())
	}
}

func TestDiscoveryV4IPBoundBondCooldownBucketGuardAndOrphanExpiry(t *testing.T) {
	t.Parallel()
	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()

	clk := common.NewMockClock(time.Unix(1_700_100_000, 0).UTC())
	engB := storage.NewMemEngine()
	defer engB.Close()
	// An orphan :lastping record (no :discover) as an older build could leave
	// it; the current nodeDB never creates one (UpdateLastPing needs a
	// persisted NodeID), so it is written before the nodeDB is opened.
	orphanKey := mustKey(t)
	{
		writeVersion(t, engB)
		var buf [binary.MaxVarintLen64]byte
		ob := engB.NewBatch()
		if err := ob.Set(makeNodeKey(orphanKey.NodeID(), nodeDBLastPingSuffix), buf[:binary.PutVarint(buf[:], clk.Now().Unix())]); err != nil {
			t.Fatal(err)
		}
		if err := ob.Commit(false); err != nil {
			t.Fatal(err)
		}
		_ = ob.Close()
	}
	dbB, err := NewNodeDB(engB, clk)
	if err != nil {
		t.Fatal(err)
	}
	defer dbB.Close()

	keyA := mustKey(t)
	keyB := mustKey(t)

	discA, err := NewDiscoveryV4(DiscoveryV4Config{
		Key:        keyA,
		ListenAddr: "127.0.0.1:0",
		Clock:      clk,
	})
	if err != nil {
		t.Fatal(err)
	}
	defer discA.Stop()

	discB, err := NewDiscoveryV4(DiscoveryV4Config{
		Key:              keyB,
		ListenAddr:       "127.0.0.1:0",
		NodeDB:           dbB,
		FindNodeCooldown: 10 * time.Second,
		Clock:            clk,
	})
	if err != nil {
		t.Fatal(err)
	}
	defer discB.Stop()

	// Populate a target node in B
	knownKey := mustKey(t)
	discB.AddNode(&p2p.Enode{ID: knownKey.NodeID(), IP: net.IPv4(10, 1, 1, 1), TCP: 35995, UDP: 35995})

	if err := discA.Start(ctx); err != nil {
		t.Fatal(err)
	}
	if err := discB.Start(ctx); err != nil {
		t.Fatal(err)
	}

	// 1. Unbonded PacketPing from unknown sender MUST NOT persist :lastping to disk before reciprocal Pong!
	unbondedKey := mustKey(t)
	unbondedPing := encodePingRLP(pingPacket{
		Version:    DiscV4Version,
		From:       rpcEndpoint{IP: net.IPv4(198, 51, 100, 77), UDP: 35995, TCP: 35995},
		To:         discB.selfEndpoint(),
		Expiration: uint64(clk.Now().Add(DiscV4Expiration).Unix()),
	})
	unbondedPkt, _, err := EncodeDiscV4Packet(unbondedKey, PacketPing, unbondedPing)
	if err != nil {
		t.Fatal(err)
	}
	discB.handlePacket(ctx, &net.UDPAddr{IP: net.IPv4(198, 51, 100, 77), Port: 35995}, unbondedPkt)
	if lp := dbB.LastPing(unbondedKey.NodeID()); !lp.IsZero() {
		t.Fatalf("unbonded PacketPing must NOT persist :lastping to NodeDB before Pong, got %v", lp)
	}

	// A ping timestamp for an unknown NodeID is not persisted at all.
	if err := dbB.UpdateLastPing(unbondedKey.NodeID(), clk.Now()); err != nil {
		t.Fatal(err)
	}
	if lp := dbB.LastPing(unbondedKey.NodeID()); !lp.IsZero() {
		t.Fatalf("UpdateLastPing created an orphan :lastping for an unknown NodeID: %v", lp)
	}

	// 2. Orphan :lastping entry in NodeDB (without :discover) MUST expire in ExpireNodes!
	if dbB.LastPing(orphanKey.NodeID()).IsZero() {
		t.Fatal("expected orphan :lastping to exist before expiry")
	}
	clk.Advance(25 * time.Hour)
	expired, err := dbB.ExpireNodes(NodeDBExpiration, nil)
	if err != nil {
		t.Fatal(err)
	}
	if expired < 1 {
		t.Fatalf("expected ExpireNodes to delete orphan :lastping entry, got expired=%d", expired)
	}
	if !dbB.LastPing(orphanKey.NodeID()).IsZero() {
		t.Fatal("orphan :lastping still present after ExpireNodes")
	}

	// 3. Complete IP-bound Ping->Pong bond between A (127.0.0.1) and B
	if err := discA.Ping(ctx, discB.SelfEnode()); err != nil {
		t.Fatalf("discA.Ping(B): %v", err)
	}
	deadline := time.Now().Add(2 * time.Second)
	for !dbB.HasBondWithIP(keyA.NodeID(), net.IPv4(127, 0, 0, 1), DiscV4BondExpiration) && time.Now().Before(deadline) {
		time.Sleep(10 * time.Millisecond)
	}
	if !dbB.HasBondWithIP(keyA.NodeID(), net.IPv4(127, 0, 0, 1), DiscV4BondExpiration) {
		t.Fatal("expected IP-bound bond for keyA at 127.0.0.1")
	}
	// Spoofed/different IP MUST NOT satisfy HasBondWithIP!
	if dbB.HasBondWithIP(keyA.NodeID(), net.IPv4(203, 0, 113, 9), DiscV4BondExpiration) {
		t.Fatal("HasBondWithIP unexpectedly accepted mismatched IP 203.0.113.9")
	}

	// Verify PacketPing signed by keyA from spoofed IP 203.0.113.9 does NOT poison keyA's IP in B's table!
	spoofPing := encodePingRLP(pingPacket{
		Version:    DiscV4Version,
		From:       rpcEndpoint{IP: net.IPv4(203, 0, 113, 9), UDP: 44444, TCP: 44444},
		To:         discB.selfEndpoint(),
		Expiration: uint64(clk.Now().Add(DiscV4Expiration).Unix()),
	})
	spoofPingPkt, _, err := EncodeDiscV4Packet(keyA, PacketPing, spoofPing)
	if err != nil {
		t.Fatal(err)
	}
	discB.handlePacket(ctx, &net.UDPAddr{IP: net.IPv4(203, 0, 113, 9), Port: 44444}, spoofPingPkt)
	if storedA, ok := dbB.Node(keyA.NodeID()); !ok || !storedA.IP.Equal(net.IPv4(127, 0, 0, 1)) {
		t.Fatalf("spoofed-IP PacketPing poisoned bonded node IP: ok=%v node=%+v", ok, storedA)
	}

	// 4. Per-sender PacketFindNode cooldown on B (10s):
	// First FindNode succeeds; immediate second FindNode is rate-limited; advancing MockClock >10s succeeds again!
	if _, err := discA.FindNode(ctx, discB.SelfEnode(), knownKey.NodeID()); err != nil {
		t.Fatalf("first FindNode failed: %v", err)
	}
	if _, err := discA.FindNode(ctx, discB.SelfEnode(), knownKey.NodeID()); !errors.Is(err, ErrDiscTimeout) {
		t.Fatalf("immediate second FindNode within cooldown = %v, want ErrDiscTimeout", err)
	}
	clk.Advance(11 * time.Second)
	if _, err := discA.FindNode(ctx, discB.SelfEnode(), knownKey.NodeID()); err != nil {
		t.Fatalf("FindNode after cooldown advance failed: %v", err)
	}

	// 5. Unbonded PacketNeighbors bucket-poisoning guard:
	// Fill one specific bucket in discA (distinct from discB's own bucket!) with 16 IP-bonded nodes,
	// then have discB return 16 unbonded nodes in that EXACT bucket -> NONE of discA's 16 bonded
	// bucket entries may be evicted!
	targetDist := 256
	if LogDist(discA.selfHash, keyB.NodeID().KeccakHash()) == targetDist {
		targetDist = 255
	}
	var bondedInBucket []p2p.NodeID
	for len(bondedInBucket) < DiscV4BucketSize {
		k := mustKey(t)
		if LogDist(discA.selfHash, k.NodeID().KeccakHash()) != targetDist {
			continue
		}
		ip := net.IPv4(10, 20, 0, byte(len(bondedInBucket)+1))
		en := &p2p.Enode{ID: k.NodeID(), IP: ip, TCP: 35995, UDP: 35995}
		_ = discA.db.UpdateNode(en)
		_ = discA.db.UpdateLastPongFromIP(en.ID, ip, clk.Now())
		discA.AddNode(en)
		bondedInBucket = append(bondedInBucket, en.ID)
	}

	// Replace discB's table with 16 unbonded sybils that ALL map to targetDist on discA!
	discB.mu.Lock()
	discB.buckets = [257][]*p2p.Enode{}
	discB.mu.Unlock()
	var sybils []p2p.NodeID
	for len(sybils) < DiscV4BucketSize {
		k := mustKey(t)
		if LogDist(discA.selfHash, k.NodeID().KeccakHash()) != targetDist {
			continue
		}
		en := &p2p.Enode{ID: k.NodeID(), IP: net.IPv4(192, 0, 2, byte(len(sybils)+1)), TCP: 35995, UDP: 35995}
		discB.AddNode(en)
		sybils = append(sybils, en.ID)
	}

	clk.Advance(11 * time.Second)
	returned, err := discA.FindNode(ctx, discB.SelfEnode(), sybils[0])
	if err != nil {
		t.Fatalf("FindNode for sybils: %v", err)
	}
	if len(returned) == 0 {
		t.Fatal("expected FindNode to return candidate neighbors")
	}

	discA.mu.Lock()
	bucketAfter := append([]*p2p.Enode(nil), discA.buckets[targetDist]...)
	discA.mu.Unlock()
	if len(bucketAfter) != DiscV4BucketSize {
		t.Fatalf("bucket len = %d, want %d", len(bucketAfter), DiscV4BucketSize)
	}
	presentAfter := make(map[p2p.NodeID]bool, len(bucketAfter))
	for _, n := range bucketAfter {
		presentAfter[n.ID] = true
	}
	for _, bid := range bondedInBucket {
		if !presentAfter[bid] {
			t.Fatalf("bonded bucket entry %s was evicted by unbonded PacketNeighbors!", bid.ShortHex())
		}
	}
	for _, sid := range sybils {
		if _, persisted := discA.db.Node(sid); persisted {
			t.Fatalf("unbonded third-party neighbor %s should NOT be persisted to NodeDB", sid.ShortHex())
		}
	}
}

func TestLegacyServerWildcardBindWithDiscovery(t *testing.T) {
	t.Parallel()
	for _, addr := range []string{"0.0.0.0:0", "[::]:0"} {
		addr := addr
		t.Run(addr, func(t *testing.T) {
			ctx, cancel := context.WithCancel(context.Background())
			defer cancel()

			srv, err := NewServer(ServerConfig{
				Key:         mustKey(t),
				ListenAddr:  addr,
				NoDiscovery: false,
			})
			if err != nil {
				t.Fatalf("NewServer(%q): %v", addr, err)
			}
			if err := srv.Start(ctx); err != nil {
				t.Fatalf("Start(%q): %v", addr, err)
			}
			defer func() {
				if err := srv.Stop(); err != nil {
					t.Errorf("Stop(%q): %v", addr, err)
				}
			}()
			if srv.Discovery() == nil {
				t.Fatalf("Start(%q): expected non-nil DiscoveryV4", addr)
			}
			if got := srv.Discovery().LocalAddr(); got == nil || got.Port == 0 {
				t.Fatalf("Start(%q): invalid DiscoveryV4 LocalAddr %v", addr, got)
			}
		})
	}
}

func TestDiscV4BondedFindNodeTokenBucketBurst(t *testing.T) {
	t.Parallel()
	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()

	clk := common.NewMockClock(time.Unix(1_700_000_000, 0).UTC())
	keyA := mustKey(t)
	keyB := mustKey(t)

	discA, err := NewDiscoveryV4(DiscoveryV4Config{
		Key:        keyA,
		ListenAddr: "127.0.0.1:0",
		Clock:      clk,
	})
	if err != nil {
		t.Fatal(err)
	}
	defer discA.Stop()

	discB, err := NewDiscoveryV4(DiscoveryV4Config{
		Key:        keyB,
		ListenAddr: "127.0.0.1:0",
		Clock:      clk,
	})
	if err != nil {
		t.Fatal(err)
	}
	defer discB.Stop()

	knownKey := mustKey(t)
	discB.AddNode(&p2p.Enode{ID: knownKey.NodeID(), IP: net.IPv4(10, 1, 1, 2), TCP: 35995, UDP: 35995})

	if err := discA.Start(ctx); err != nil {
		t.Fatal(err)
	}
	if err := discB.Start(ctx); err != nil {
		t.Fatal(err)
	}
	if err := discA.Ping(ctx, discB.SelfEnode()); err != nil {
		t.Fatalf("discA.Ping(B): %v", err)
	}
	deadline := time.Now().Add(2 * time.Second)
	for !discB.db.HasBondWithIP(keyA.NodeID(), net.IPv4(127, 0, 0, 1), DiscV4BondExpiration) && time.Now().Before(deadline) {
		time.Sleep(10 * time.Millisecond)
	}

	// Legitimate 150ms-apart bonded FINDNODE burst (10 consecutive calls at 8/s refill) MUST succeed!
	for i := 0; i < 10; i++ {
		if _, err := discA.FindNode(ctx, discB.SelfEnode(), knownKey.NodeID()); err != nil {
			t.Fatalf("150ms-spaced bonded FindNode #%d failed: %v", i, err)
		}
		clk.Advance(150 * time.Millisecond)
	}

	// Instant flood of DiscV4FindNodeBurst (8) requests at dt=0 succeeds, 9th is rate-limited until refill!
	clk.Advance(2 * time.Second)
	for i := 0; i < DiscV4FindNodeBurst; i++ {
		if _, err := discA.FindNode(ctx, discB.SelfEnode(), knownKey.NodeID()); err != nil {
			t.Fatalf("burst FindNode #%d failed: %v", i, err)
		}
	}
	if _, err := discA.FindNode(ctx, discB.SelfEnode(), knownKey.NodeID()); !errors.Is(err, ErrDiscTimeout) {
		t.Fatalf("post-burst FindNode flood err = %v, want ErrDiscTimeout", err)
	}
	clk.Advance(DiscV4FindNodeCooldown)
	if _, err := discA.FindNode(ctx, discB.SelfEnode(), knownKey.NodeID()); err != nil {
		t.Fatalf("FindNode after 1-token refill failed: %v", err)
	}
}

func TestDiscV4FindNodeEmptyAndSelfOnlyNeighborsReply(t *testing.T) {
	t.Parallel()
	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()

	keyA := mustKey(t)
	keyB := mustKey(t)
	dbA, err := NewNodeDB(storage.NewMemEngine(), nil)
	if err != nil {
		t.Fatal(err)
	}
	dbB, err := NewNodeDB(storage.NewMemEngine(), nil)
	if err != nil {
		t.Fatal(err)
	}

	discA, err := NewDiscoveryV4(DiscoveryV4Config{
		Key:        keyA,
		ListenAddr: "127.0.0.1:0",
		NodeDB:     dbA,
	})
	if err != nil {
		t.Fatal(err)
	}
	defer discA.Stop()
	discB, err := NewDiscoveryV4(DiscoveryV4Config{
		Key:        keyB,
		ListenAddr: "127.0.0.1:0",
		NodeDB:     dbB,
	})
	if err != nil {
		t.Fatal(err)
	}
	defer discB.Stop()

	if err := discA.Start(ctx); err != nil {
		t.Fatal(err)
	}
	if err := discB.Start(ctx); err != nil {
		t.Fatal(err)
	}

	// Bond A <-> B; B's routing table now contains ONLY A (self to A!).
	if err := discA.Ping(ctx, discB.SelfEnode()); err != nil {
		t.Fatalf("Ping(B): %v", err)
	}
	deadline := time.Now().Add(2 * time.Second)
	for !discB.db.HasBondWithIP(keyA.NodeID(), net.IPv4(127, 0, 0, 1), DiscV4BondExpiration) && time.Now().Before(deadline) {
		time.Sleep(10 * time.Millisecond)
	}

	// 1. Self-only NEIGHBORS reply: B returns [A], A filters self -> must succeed
	// with empty slice (no ErrDiscTimeout, no RecordFindFail!).
	nodes, err := discA.FindNode(ctx, discB.SelfEnode(), keyB.NodeID())
	if err != nil {
		t.Fatalf("self-only NEIGHBORS FindNode err = %v, want nil", err)
	}
	if len(nodes) != 0 {
		t.Fatalf("self-only NEIGHBORS FindNode len = %d, want 0", len(nodes))
	}
	if fails := dbA.FindFails(keyB.NodeID()); fails != 0 {
		t.Fatalf("self-only NEIGHBORS recorded findFails = %d, want 0", fails)
	}

	// 2. Truly empty NEIGHBORS reply: clear B's buckets so B sends empty NEIGHBORS.
	discB.mu.Lock()
	for i := range discB.buckets {
		discB.buckets[i] = nil
	}
	discB.mu.Unlock()

	nodes, err = discA.FindNode(ctx, discB.SelfEnode(), keyB.NodeID())
	if err != nil {
		t.Fatalf("empty NEIGHBORS FindNode err = %v, want nil", err)
	}
	if len(nodes) != 0 {
		t.Fatalf("empty NEIGHBORS FindNode len = %d, want 0", len(nodes))
	}
	if fails := dbA.FindFails(keyB.NodeID()); fails != 0 {
		t.Fatalf("empty NEIGHBORS recorded findFails = %d, want 0", fails)
	}
}
