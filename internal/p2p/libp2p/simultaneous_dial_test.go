package libp2p

import (
	"bytes"
	"context"
	"errors"
	"fmt"
	"io"
	"slices"
	"sync"
	"syscall"
	"testing"
	"time"

	"github.com/libp2p/go-libp2p/core/network"
	"github.com/libp2p/go-libp2p/core/peer"
	lp2pproto "github.com/libp2p/go-libp2p/core/protocol"
	"github.com/libp2p/go-libp2p/core/sec"
	"github.com/libp2p/go-libp2p/p2p/net/swarm"
	"github.com/libp2p/go-libp2p/p2p/protocol/identify"
	ma "github.com/multiformats/go-multiaddr"

	"github.com/zenon-network/go-zenon-v1/internal/common"
	"github.com/zenon-network/go-zenon-v1/internal/p2p"
)

func orderedKeyPair(t *testing.T) (lowKey, highKey *p2p.PrivateKey) {
	t.Helper()
	k1 := mustKey(t)
	k2 := mustKey(t)
	id1, id2 := k1.NodeID(), k2.NodeID()
	if bytes.Compare(id1[:], id2[:]) < 0 {
		return k1, k2
	}
	return k2, k1
}

type activeSession struct {
	peer   p2p.Peer
	gotMsg chan p2p.Msg
}

// exchangeProto sends one subprotocol frame (code = BaseProtocolLength) upon
// entry, waits to receive one from the remote peer, notifies onReady, and then
// blocks until the session terminates.
func exchangeProto(onReady chan<- activeSession) p2p.Protocol {
	return p2p.Protocol{
		Name:    "eth",
		Version: 61,
		Length:  9,
		Run: func(pr p2p.Peer, rw p2p.MsgReadWriter) error {
			if err := rw.WriteMsg(p2p.Msg{
				Code:    p2p.BaseProtocolLength,
				Payload: []byte("hello"),
			}); err != nil {
				return err
			}
			msg, err := rw.ReadMsg()
			if err != nil {
				return err
			}
			ch := make(chan p2p.Msg, 1)
			ch <- msg
			select {
			case onReady <- activeSession{peer: pr, gotMsg: ch}:
			default:
			}
			for {
				if _, err := rw.ReadMsg(); err != nil {
					return err
				}
			}
		},
	}
}

func doRawHandshake(t *testing.T, st network.Stream, key *p2p.PrivateKey, name string) p2p.ProtoHandshake {
	t.Helper()
	_ = st.SetDeadline(time.Now().Add(5 * time.Second))
	defer func() { _ = st.SetDeadline(time.Time{}) }()
	hs := p2p.ProtoHandshake{
		Version:    p2p.BaseProtocolVersion,
		Name:       name,
		Caps:       []p2p.Cap{{Name: "eth", Version: 61}},
		ListenPort: 35995,
		ID:         key.NodeID(),
	}
	errCh := make(chan error, 1)
	go func() {
		errCh <- WriteStreamFrame(st, p2p.Msg{
			Code:    p2p.HandshakeMsgCode,
			Payload: p2p.EncodeProtoHandshake(hs),
		}, HandshakePayloadCap)
	}()
	msg, err := ReadStreamFrame(st, HandshakePayloadCap)
	if werr := <-errCh; werr != nil {
		t.Fatalf("write raw handshake: %v", werr)
	}
	if err != nil {
		t.Fatalf("read raw handshake: %v", err)
	}
	if msg.Code != p2p.HandshakeMsgCode {
		t.Fatalf("raw handshake got code %d, want %d", msg.Code, p2p.HandshakeMsgCode)
	}
	remote, err := p2p.DecodeProtoHandshake(msg.Payload)
	if err != nil {
		t.Fatalf("decode raw handshake: %v", err)
	}
	return remote
}

func TestSimultaneousDialTieBreakerConvergesOnFirstTry(t *testing.T) {
	t.Parallel()

	for round := 0; round < 6; round++ {
		round := round
		t.Run(fmt.Sprintf("round-%d", round), func(t *testing.T) {
			t.Parallel()
			ctx, cancel := context.WithCancel(context.Background())
			defer cancel()

			lowKey, highKey := orderedKeyPair(t)
			readyLow := make(chan activeSession, 4)
			readyHigh := make(chan activeSession, 4)

			srvLow := startTestServer(ctx, t, ServerConfig{
				Key:              lowKey,
				Name:             "low",
				Protocols:        []p2p.Protocol{exchangeProto(readyLow)},
				DisableDHT:       true,
				DialLoopInterval: time.Hour, // forbid retries: must converge on first attempt
			})
			srvHigh := startTestServer(ctx, t, ServerConfig{
				Key:              highKey,
				Name:             "high",
				Protocols:        []p2p.Protocol{exchangeProto(readyHigh)},
				DisableDHT:       true,
				DialLoopInterval: time.Hour,
			})

			lowAI, err := peer.AddrInfoFromString(srvLow.ListenAddr())
			if err != nil {
				t.Fatal(err)
			}
			highAI, err := peer.AddrInfoFromString(srvHigh.ListenAddr())
			if err != nil {
				t.Fatal(err)
			}

			// Barrier-synchronize simultaneous dials in both directions.
			gate := make(chan struct{})
			dialErrLow := make(chan error, 1)
			dialErrHigh := make(chan error, 1)
			go func() {
				<-gate
				dialErrLow <- srvLow.dialAddrInfo(ctx, *highAI)
			}()
			go func() {
				<-gate
				dialErrHigh <- srvHigh.dialAddrInfo(ctx, *lowAI)
			}()
			close(gate)

			// Both sides must establish a single healthy bidirectional session without retry.
			select {
			case <-readyLow:
			case <-time.After(5 * time.Second):
				var eLow, eHigh error
				select {
				case eLow = <-dialErrLow:
				default:
				}
				select {
				case eHigh = <-dialErrHigh:
				default:
				}
				t.Fatalf("srvLow did not complete bidirectional session (lowPeers=%d highPeers=%d lowConns=%d highConns=%d lowCD=%d highCD=%d eLow=%v eHigh=%v)",
					srvLow.PeerCount(), srvHigh.PeerCount(),
					len(srvLow.Host().Network().Conns()), len(srvHigh.Host().Network().Conns()),
					len(srvLow.dialCooldowns), len(srvHigh.dialCooldowns), eLow, eHigh)
			}
			select {
			case <-readyHigh:
			case <-time.After(5 * time.Second):
				t.Fatalf("srvHigh did not complete bidirectional session (peers=%d)", srvHigh.PeerCount())
			}

			waitUntilWithin(t, "both servers settle at 1 peer with no in-flight handshakes", 3*time.Second, func() bool {
				srvLow.mu.RLock()
				lowOK := len(srvLow.peers) == 1 && len(srvLow.inFlightHandshakes) == 0 && len(srvLow.outboundHandshaking) == 0
				srvLow.mu.RUnlock()
				srvHigh.mu.RLock()
				highOK := len(srvHigh.peers) == 1 && len(srvHigh.inFlightHandshakes) == 0 && len(srvHigh.outboundHandshaking) == 0
				srvHigh.mu.RUnlock()
				return lowOK && highOK
			})

			if !srvLow.Host().ConnManager().IsProtected(srvHigh.PeerID(), PeerProtectionTag) {
				t.Fatal("srvLow lost PeerProtectionTag for srvHigh")
			}
			if !srvHigh.Host().ConnManager().IsProtected(srvLow.PeerID(), PeerProtectionTag) {
				t.Fatal("srvHigh lost PeerProtectionTag for srvLow")
			}
			if _, cooling := srvLow.dialCooldownFor(srvHigh.PeerID()); cooling {
				t.Fatal("srvLow recorded dial cooldown for healthy simultaneous-dial peer")
			}
		})
	}
}

func TestSimultaneousDialHighIDYieldsUnestablishedOutboundToInbound(t *testing.T) {
	t.Parallel()
	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()

	lowKey, highKey := orderedKeyPair(t)
	clk := common.NewMockClock(time.Unix(1_750_000_000, 0))

	// Use a protocol that waits on ReadMsg without sending a frame, so we control
	// exactly when established flips on srvHigh.
	gotAppMsg := make(chan string, 4)
	waitReadProto := p2p.Protocol{
		Name:    "eth",
		Version: 61,
		Length:  9,
		Run: func(pr p2p.Peer, rw p2p.MsgReadWriter) error {
			for {
				msg, err := rw.ReadMsg()
				if err != nil {
					return err
				}
				gotAppMsg <- fmt.Sprintf("inbound=%v:%s", pr.Inbound(), string(msg.Payload))
			}
		},
	}

	srvHigh := startTestServer(ctx, t, ServerConfig{
		Key:              highKey,
		Name:             "high",
		Protocols:        []p2p.Protocol{waitReadProto},
		DisableDHT:       true,
		Clock:            clk,
		DialLoopInterval: time.Hour,
	})

	lowHost := newRawSecp256k1Host(t, lowKey)
	outStreamCh := make(chan network.Stream, 1)
	lowHost.SetStreamHandler(EthStreamProtocolID, func(s network.Stream) {
		doRawHandshake(t, s, lowKey, "low-raw")
		outStreamCh <- s
	})

	lowAddr := fmt.Sprintf("%s/p2p/%s", lowHost.Addrs()[0].String(), lowHost.ID().String())
	if err := srvHigh.AddPeer(lowAddr); err != nil {
		t.Fatalf("AddPeer: %v", err)
	}

	var outStream network.Stream
	select {
	case outStream = <-outStreamCh:
	case <-time.After(5 * time.Second):
		t.Fatal("timed out waiting for srvHigh outbound stream")
	}
	defer outStream.Reset()

	// Wait until srvHigh admits the outbound stream (unestablished).
	waitUntilWithin(t, "srvHigh admits outbound peer", 3*time.Second, func() bool {
		peers := srvHigh.Peers()
		return len(peers) == 1 && !peers[0].Inbound
	})

	// Now lowHost opens an inbound stream on the SAME underlying Yamux connection.
	highAI, err := peer.AddrInfoFromString(srvHigh.ListenAddr())
	if err != nil {
		t.Fatal(err)
	}
	inStream, err := lowHost.NewStream(ctx, highAI.ID, EthStreamProtocolID)
	if err != nil {
		t.Fatalf("lowHost NewStream: %v", err)
	}
	defer inStream.Reset()
	doRawHandshake(t, inStream, lowKey, "low-raw")

	// The superseded outbound stream must be retired cleanly, while srvHigh
	// switches to the inbound stream without closing the shared Yamux connection.
	if got := readDiscOrNextFromStream(t, outStream); got != p2p.DiscAlreadyConnected {
		t.Fatalf("superseded outbound stream DiscReason = %v, want %v", got, p2p.DiscAlreadyConnected)
	}

	// Send an app frame on the winning inbound stream to verify it is alive.
	if err := WriteStreamFrame(inStream, p2p.Msg{
		Code:    p2p.BaseProtocolLength,
		Payload: []byte("winner"),
	}, p2p.MaxMsgSize); err != nil {
		t.Fatalf("write on winning inbound stream: %v", err)
	}
	select {
	case got := <-gotAppMsg:
		if got != "inbound=true:winner" {
			t.Fatalf("received %q, want %q", got, "inbound=true:winner")
		}
	case <-time.After(3 * time.Second):
		t.Fatal("winning inbound stream did not deliver message")
	}

	if peers := srvHigh.Peers(); len(peers) != 1 || !peers[0].Inbound {
		t.Fatalf("srvHigh peers = %+v, want 1 inbound peer", peers)
	}
	if !srvHigh.Host().ConnManager().IsProtected(lowHost.ID(), PeerProtectionTag) {
		t.Fatal("srvHigh lost PeerProtectionTag after superseding outbound with inbound")
	}
	if _, cooling := srvHigh.dialCooldownFor(lowHost.ID()); cooling {
		t.Fatal("srvHigh should not record dial failure for superseded outbound peer")
	}

	// Security check: a second inbound stream from lowHost MUST now be rejected
	// immediately with DiscAlreadyConnected (cannot churn the inbound peer).
	dupIn, err := lowHost.NewStream(ctx, highAI.ID, EthStreamProtocolID)
	if err != nil {
		t.Fatalf("open dup inbound stream: %v", err)
	}
	defer dupIn.Reset()
	if got := readDiscOrNextFromStream(t, dupIn); got != p2p.DiscAlreadyConnected {
		t.Fatalf("second inbound stream DiscReason = %v, want %v", got, p2p.DiscAlreadyConnected)
	}
}

func TestSimultaneousDialLowIDReplacesUnestablishedInboundWithOutbound(t *testing.T) {
	t.Parallel()
	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()

	lowKey, highKey := orderedKeyPair(t)
	clk := common.NewMockClock(time.Unix(1_750_000_000, 0))

	gotAppMsg := make(chan string, 4)
	waitReadProto := p2p.Protocol{
		Name:    "eth",
		Version: 61,
		Length:  9,
		Run: func(pr p2p.Peer, rw p2p.MsgReadWriter) error {
			for {
				msg, err := rw.ReadMsg()
				if err != nil {
					return err
				}
				gotAppMsg <- fmt.Sprintf("inbound=%v:%s", pr.Inbound(), string(msg.Payload))
			}
		},
	}

	srvLow := startTestServer(ctx, t, ServerConfig{
		Key:                      lowKey,
		Name:                     "low",
		Protocols:                []p2p.Protocol{waitReadProto},
		DisableDHT:               true,
		EnforceLoopbackOriginCap: true,
		Clock:                    clk,
		DialLoopInterval:         time.Hour,
	})

	highHost := newRawSecp256k1Host(t, highKey)
	outAccepted := make(chan network.Stream, 1)
	highHost.SetStreamHandler(EthStreamProtocolID, func(s network.Stream) {
		doRawHandshake(t, s, highKey, "high-raw")
		outAccepted <- s
	})

	lowAI, err := peer.AddrInfoFromString(srvLow.ListenAddr())
	if err != nil {
		t.Fatal(err)
	}
	if err := highHost.Connect(ctx, *lowAI); err != nil {
		t.Fatalf("highHost Connect: %v", err)
	}

	// First, highHost opens an inbound stream to srvLow and completes handshake
	// without sending an app message (unestablished inbound peer).
	inStream, err := highHost.NewStream(ctx, lowAI.ID, EthStreamProtocolID)
	if err != nil {
		t.Fatalf("highHost NewStream: %v", err)
	}
	defer inStream.Reset()
	doRawHandshake(t, inStream, highKey, "high-raw")

	waitUntilWithin(t, "srvLow admits inbound peer", 3*time.Second, func() bool {
		peers := srvLow.Peers()
		return len(peers) == 1 && peers[0].Inbound
	})

	// Deterministically drive the race where srvLow's concurrent outbound stream
	// was already opened before the inbound stream was admitted.
	outStream, err := srvLow.Host().NewStream(ctx, highHost.ID(), EthStreamProtocolID)
	if err != nil {
		t.Fatalf("srvLow NewStream: %v", err)
	}
	remoteMA := outStream.Conn().RemoteMultiaddr()
	origin, _ := OriginGroupFromAddrs([]ma.Multiaddr{remoteMA}, false)
	setupDone := make(chan setupOutcome, 1)
	go func() {
		setupDone <- srvLow.setupStream(outStream, highHost.ID(), highKey.NodeID(), remoteMA, origin, false, false, nil)
	}()

	var remoteOut network.Stream
	select {
	case remoteOut = <-outAccepted:
	case <-time.After(5 * time.Second):
		t.Fatal("timed out waiting for highHost to accept srvLow outbound stream")
	}
	defer remoteOut.Reset()

	// The losing inbound stream must be retired with DiscAlreadyConnected.
	if got := readDiscOrNextFromStream(t, inStream); got != p2p.DiscAlreadyConnected {
		t.Fatalf("superseded inbound stream DiscReason = %v, want %v", got, p2p.DiscAlreadyConnected)
	}

	// Send an app frame on the winning outbound stream over the shared connection.
	if err := WriteStreamFrame(remoteOut, p2p.Msg{
		Code:    p2p.BaseProtocolLength,
		Payload: []byte("outbound-wins"),
	}, p2p.MaxMsgSize); err != nil {
		t.Fatalf("write on winning outbound stream: %v", err)
	}
	select {
	case got := <-gotAppMsg:
		if got != "inbound=false:outbound-wins" {
			t.Fatalf("received %q, want %q", got, "inbound=false:outbound-wins")
		}
	case <-time.After(3 * time.Second):
		t.Fatal("winning outbound stream did not deliver message")
	}

	// Verify originCounts and inboundSem were cleaned up atomically upon replacement.
	waitUntilWithin(t, "inboundSem released and originCounts zeroed", 3*time.Second, func() bool {
		srvLow.mu.RLock()
		oc := len(srvLow.originCounts)
		pc := len(srvLow.peers)
		srvLow.mu.RUnlock()
		return pc == 1 && oc == 0 && len(srvLow.inboundSem) == 0
	})
	if !srvLow.Host().ConnManager().IsProtected(highHost.ID(), PeerProtectionTag) {
		t.Fatal("srvLow lost PeerProtectionTag after superseding inbound with outbound")
	}

	cancel()
	select {
	case outcome := <-setupDone:
		if outcome != setupAdmitted {
			t.Fatalf("setupStream outcome = %v, want setupAdmitted", outcome)
		}
	case <-time.After(3 * time.Second):
		t.Fatal("setupStream did not exit on cancel")
	}
}

func TestSimultaneousDialSecurityGuardsPreventChurn(t *testing.T) {
	t.Parallel()

	t.Run("cannot-churn-inbound-peer-after-single-supersede", func(t *testing.T) {
		t.Parallel()
		ctx, cancel := context.WithCancel(context.Background())
		defer cancel()

		lowKey, highKey := orderedKeyPair(t)
		clk := common.NewMockClock(time.Unix(1_750_000_000, 0))
		srvHigh := startTestServer(ctx, t, ServerConfig{
			Key:              highKey,
			Name:             "high",
			DisableDHT:       true,
			Clock:            clk,
			DialLoopInterval: time.Hour,
		})

		lowHost := newRawSecp256k1Host(t, lowKey)
		outCh := make(chan network.Stream, 1)
		lowHost.SetStreamHandler(EthStreamProtocolID, func(s network.Stream) {
			doRawHandshake(t, s, lowKey, "low-raw")
			outCh <- s
		})

		lowAddr := fmt.Sprintf("%s/p2p/%s", lowHost.Addrs()[0].String(), lowHost.ID().String())
		if err := srvHigh.AddPeer(lowAddr); err != nil {
			t.Fatal(err)
		}
		outStream := <-outCh
		defer outStream.Reset()

		waitUntilWithin(t, "srvHigh admits outbound peer", 3*time.Second, func() bool {
			return srvHigh.PeerCount() == 1
		})

		// First inbound stream supersedes the simultaneous outbound stream once.
		highAI, _ := peer.AddrInfoFromString(srvHigh.ListenAddr())
		in1, err := lowHost.NewStream(ctx, highAI.ID, EthStreamProtocolID)
		if err != nil {
			t.Fatal(err)
		}
		defer in1.Reset()
		doRawHandshake(t, in1, lowKey, "low-raw")
		if got := readDiscOrNextFromStream(t, outStream); got != p2p.DiscAlreadyConnected {
			t.Fatalf("superseded outbound DiscReason = %v, want %v", got, p2p.DiscAlreadyConnected)
		}

		// Subsequent inbound streams within the same window MUST all be rejected
		// with DiscAlreadyConnected — a remote peer cannot churn an inbound peer.
		for i := 0; i < 3; i++ {
			dupIn, err := lowHost.NewStream(ctx, highAI.ID, EthStreamProtocolID)
			if err != nil {
				t.Fatal(err)
			}
			if got := readDiscOrNextFromStream(t, dupIn); got != p2p.DiscAlreadyConnected {
				_ = dupIn.Reset()
				t.Fatalf("dup inbound %d DiscReason = %v, want %v", i, got, p2p.DiscAlreadyConnected)
			}
			_ = dupIn.Reset()
		}
		if peers := srvHigh.Peers(); len(peers) != 1 || !peers[0].Inbound {
			t.Fatalf("surviving inbound peer disturbed: %+v", peers)
		}
	})

	t.Run("cannot-supersede-after-grace-window-expires", func(t *testing.T) {
		t.Parallel()
		ctx, cancel := context.WithCancel(context.Background())
		defer cancel()

		lowKey, highKey := orderedKeyPair(t)
		clk := common.NewMockClock(time.Unix(1_750_000_000, 0))
		srvHigh := startTestServer(ctx, t, ServerConfig{
			Key:              highKey,
			Name:             "high",
			DisableDHT:       true,
			Clock:            clk,
			DialLoopInterval: time.Hour,
		})

		lowHost := newRawSecp256k1Host(t, lowKey)
		outCh := make(chan network.Stream, 1)
		lowHost.SetStreamHandler(EthStreamProtocolID, func(s network.Stream) {
			doRawHandshake(t, s, lowKey, "low-raw")
			outCh <- s
		})

		lowAddr := fmt.Sprintf("%s/p2p/%s", lowHost.Addrs()[0].String(), lowHost.ID().String())
		if err := srvHigh.AddPeer(lowAddr); err != nil {
			t.Fatal(err)
		}
		outStream := <-outCh
		defer outStream.Reset()

		waitUntilWithin(t, "srvHigh admits outbound peer", 3*time.Second, func() bool {
			return srvHigh.PeerCount() == 1
		})

		// Advance clock past simultaneousDialWindow.
		clk.Advance(simultaneousDialWindow + time.Second)

		highAI, _ := peer.AddrInfoFromString(srvHigh.ListenAddr())
		dupIn, err := lowHost.NewStream(ctx, highAI.ID, EthStreamProtocolID)
		if err != nil {
			t.Fatal(err)
		}
		defer dupIn.Reset()
		if got := readDiscOrNextFromStream(t, dupIn); got != p2p.DiscAlreadyConnected {
			t.Fatalf("dup inbound after grace window DiscReason = %v, want %v", got, p2p.DiscAlreadyConnected)
		}
		if peers := srvHigh.Peers(); len(peers) != 1 || peers[0].Inbound {
			t.Fatalf("expired outbound peer was churned: %+v", peers)
		}
	})

	t.Run("lowID-outbound-rejects-highID-inbound-even-within-window", func(t *testing.T) {
		t.Parallel()
		ctx, cancel := context.WithCancel(context.Background())
		defer cancel()

		lowKey, highKey := orderedKeyPair(t)
		clk := common.NewMockClock(time.Unix(1_750_000_000, 0))
		srvLow := startTestServer(ctx, t, ServerConfig{
			Key:              lowKey,
			Name:             "low",
			DisableDHT:       true,
			Clock:            clk,
			DialLoopInterval: time.Hour,
		})

		highHost := newRawSecp256k1Host(t, highKey)
		outCh := make(chan network.Stream, 1)
		highHost.SetStreamHandler(EthStreamProtocolID, func(s network.Stream) {
			doRawHandshake(t, s, highKey, "high-raw")
			outCh <- s
		})

		highAddr := fmt.Sprintf("%s/p2p/%s", highHost.Addrs()[0].String(), highHost.ID().String())
		if err := srvLow.AddPeer(highAddr); err != nil {
			t.Fatal(err)
		}
		outStream := <-outCh
		defer outStream.Reset()

		waitUntilWithin(t, "srvLow admits outbound peer", 3*time.Second, func() bool {
			return srvLow.PeerCount() == 1
		})

		lowAI, _ := peer.AddrInfoFromString(srvLow.ListenAddr())
		dupIn, err := highHost.NewStream(ctx, lowAI.ID, EthStreamProtocolID)
		if err != nil {
			t.Fatal(err)
		}
		defer dupIn.Reset()
		if got := readDiscOrNextFromStream(t, dupIn); got != p2p.DiscAlreadyConnected {
			t.Fatalf("highID inbound against lowID outbound DiscReason = %v, want %v", got, p2p.DiscAlreadyConnected)
		}
		if peers := srvLow.Peers(); len(peers) != 1 || peers[0].Inbound {
			t.Fatalf("lowID outbound peer was replaced: %+v", peers)
		}
	})

	t.Run("shared-conn-stream-reset-within-grace-window-preserves-conn", func(t *testing.T) {
		t.Parallel()
		ctx, cancel := context.WithCancel(context.Background())
		defer cancel()

		lowKey, highKey := orderedKeyPair(t)
		clk := common.NewMockClock(time.Unix(1_750_000_000, 0))
		gotMsg := make(chan string, 2)
		proto := p2p.Protocol{
			Name:    "eth",
			Version: 61,
			Length:  9,
			Run: func(pr p2p.Peer, rw p2p.MsgReadWriter) error {
				for {
					msg, err := rw.ReadMsg()
					if err != nil {
						return err
					}
					gotMsg <- string(msg.Payload)
				}
			},
		}

		srvHigh := startTestServer(ctx, t, ServerConfig{
			Key:              highKey,
			Name:             "high",
			Protocols:        []p2p.Protocol{proto},
			DisableDHT:       true,
			Clock:            clk,
			DialLoopInterval: time.Hour,
		})

		lowHost := newRawSecp256k1Host(t, lowKey)
		outCh := make(chan network.Stream, 1)
		lowHost.SetStreamHandler(EthStreamProtocolID, func(s network.Stream) {
			doRawHandshake(t, s, lowKey, "low-raw")
			outCh <- s
		})

		lowAddr := fmt.Sprintf("%s/p2p/%s", lowHost.Addrs()[0].String(), lowHost.ID().String())
		if err := srvHigh.AddPeer(lowAddr); err != nil {
			t.Fatal(err)
		}
		outStream := <-outCh

		waitUntilWithin(t, "srvHigh admits outbound peer", 3*time.Second, func() bool {
			return srvHigh.PeerCount() == 1
		})

		// Simulate reference go-zenon resetting the losing outbound stream WITHOUT
		// sending DiscAlreadyConnected, right before opening its winning inbound
		// stream over the SAME Yamux connection.
		_ = outStream.Reset()

		// Wait until srvHigh's unestablished outbound stream finishes exiting.
		waitUntilWithin(t, "srvHigh clears reset outbound stream", 3*time.Second, func() bool {
			return srvHigh.PeerCount() == 0
		})

		// The underlying TCP/Noise/Yamux connection must STILL be open!
		if conns := lowHost.Network().ConnsToPeer(srvHigh.PeerID()); len(conns) == 0 {
			t.Fatal("resetting unestablished outbound stream during grace window closed shared Yamux connection")
		}

		// Opening the winning inbound stream on that same connection must succeed.
		highAI, _ := peer.AddrInfoFromString(srvHigh.ListenAddr())
		inStream, err := lowHost.NewStream(ctx, highAI.ID, EthStreamProtocolID)
		if err != nil {
			t.Fatalf("NewStream over preserved Yamux connection failed: %v", err)
		}
		defer inStream.Reset()
		doRawHandshake(t, inStream, lowKey, "low-raw")
		if err := WriteStreamFrame(inStream, p2p.Msg{
			Code:    p2p.BaseProtocolLength,
			Payload: []byte("survived-reset"),
		}, p2p.MaxMsgSize); err != nil {
			t.Fatal(err)
		}
		select {
		case got := <-gotMsg:
			if got != "survived-reset" {
				t.Fatalf("got %q, want %q", got, "survived-reset")
			}
		case <-time.After(3 * time.Second):
			t.Fatal("winning stream over preserved connection did not deliver message")
		}
	})

	t.Run("origin-cap-enforced-when-inbound-attempts-supersede", func(t *testing.T) {
		t.Parallel()
		ctx, cancel := context.WithCancel(context.Background())
		defer cancel()

		lowKey, highKey := orderedKeyPair(t)
		clk := common.NewMockClock(time.Unix(1_750_000_000, 0))
		// MaxPeers=6, MinConnectedPeers=1 => maxInbound=5, maxInboundPerOrigin=1.
		srvHigh := startTestServer(ctx, t, ServerConfig{
			Key:                      highKey,
			Name:                     "high",
			MinConnectedPeers:        1,
			MaxPeers:                 6,
			DisableDHT:               true,
			EnforceLoopbackOriginCap: true,
			Clock:                    clk,
			DialLoopInterval:         time.Hour,
		})
		if srvHigh.maxInboundPerOrigin < 1 {
			t.Fatalf("unexpected maxInboundPerOrigin=%d", srvHigh.maxInboundPerOrigin)
		}

		// Fill srvHigh's loopback origin cap with unrelated inbound peers.
		highAI, _ := peer.AddrInfoFromString(srvHigh.ListenAddr())
		fillers := make([]network.Stream, 0, srvHigh.maxInboundPerOrigin)
		for i := 0; i < srvHigh.maxInboundPerOrigin; i++ {
			fk := mustKey(t)
			fh := newRawSecp256k1Host(t, fk)
			if err := fh.Connect(ctx, *highAI); err != nil {
				t.Fatal(err)
			}
			st, err := fh.NewStream(ctx, highAI.ID, EthStreamProtocolID)
			if err != nil {
				t.Fatal(err)
			}
			doRawHandshake(t, st, fk, fmt.Sprintf("filler-%d", i))
			fillers = append(fillers, st)
			defer st.Reset()
		}
		waitUntilWithin(t, "fillers saturate origin cap", 3*time.Second, func() bool {
			return srvHigh.PeerCount() == srvHigh.maxInboundPerOrigin
		})

		// Now srvHigh dials lowHost outbound (unestablished, within grace window).
		lowHost := newRawSecp256k1Host(t, lowKey)
		outCh := make(chan network.Stream, 1)
		lowHost.SetStreamHandler(EthStreamProtocolID, func(s network.Stream) {
			doRawHandshake(t, s, lowKey, "low-raw")
			outCh <- s
		})
		lowAddr := fmt.Sprintf("%s/p2p/%s", lowHost.Addrs()[0].String(), lowHost.ID().String())
		if err := srvHigh.AddPeer(lowAddr); err != nil {
			t.Fatal(err)
		}
		outStream := <-outCh
		defer outStream.Reset()

		wantPeers := srvHigh.maxInboundPerOrigin + 1
		waitUntilWithin(t, "srvHigh admits outbound lowHost", 3*time.Second, func() bool {
			return srvHigh.PeerCount() == wantPeers
		})

		// lowHost attempts inbound supersede while loopback origin cap is full -> MUST fail with DiscTooManyPeers
		// and preserve the existing outbound session!
		dupIn, err := lowHost.NewStream(ctx, highAI.ID, EthStreamProtocolID)
		if err != nil {
			t.Fatal(err)
		}
		defer dupIn.Reset()
		if got := readDiscOrNextFromStream(t, dupIn); got != p2p.DiscTooManyPeers {
			t.Fatalf("inbound supersede at origin cap DiscReason = %v, want %v", got, p2p.DiscTooManyPeers)
		}

		// Outbound peer must remain intact.
		found := false
		for _, p := range srvHigh.Peers() {
			if p.ID == lowKey.NodeID() {
				found = true
				if p.Inbound {
					t.Fatal("outbound peer was replaced despite full origin cap")
				}
			}
		}
		if !found {
			t.Fatal("existing outbound peer disappeared after rejected inbound supersede")
		}
		_ = fillers
	})
}

func TestSimultaneousDialThreeNodeFullMeshWarmStart(t *testing.T) {
	t.Parallel()
	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()

	// Mirrors Phase 8B's 3-node island restart: 3 servers with each other in
	// BootstrapPeers started simultaneously with DialLoopInterval=1h (no retries).
	keys := []*p2p.PrivateKey{mustKey(t), mustKey(t), mustKey(t)}
	ports := make([]string, 3)
	addrs := make([]string, 3)
	releases := make([]func(), 3)
	for i := 0; i < 3; i++ {
		listen, maddr, rel := heldLoopbackEndpoint(t)
		pid, err := PeerIDFromNodeID(keys[i].NodeID())
		if err != nil {
			t.Fatal(err)
		}
		ports[i] = listen
		addrs[i] = fmt.Sprintf("%s/p2p/%s", maddr, pid.String())
		releases[i] = rel
	}
	for _, rel := range releases {
		rel()
	}

	ready := make([]chan activeSession, 3)
	srvs := make([]*Libp2pServer, 3)
	for i := 0; i < 3; i++ {
		ready[i] = make(chan activeSession, 8)
		var boots []string
		for j := 0; j < 3; j++ {
			if j != i {
				boots = append(boots, addrs[j])
			}
		}
		srv, err := NewServer(ServerConfig{
			Key:               keys[i],
			Name:              fmt.Sprintf("island-%d", i),
			ListenAddr:        ports[i],
			Protocols:         []p2p.Protocol{exchangeProto(ready[i])},
			BootstrapPeers:    boots,
			MinConnectedPeers: 2,
			MaxPeers:          10,
			DisableDHT:        true,
			DialLoopInterval:  time.Hour, // zero redials allowed!
		})
		if err != nil {
			t.Fatal(err)
		}
		srvs[i] = srv
		t.Cleanup(func() { _ = srv.Stop() })
	}

	// Start all 3 simultaneously behind a barrier.
	gate := make(chan struct{})
	startErrs := make(chan error, 3)
	for i := 0; i < 3; i++ {
		srv := srvs[i]
		go func() {
			<-gate
			startErrs <- srv.Start(ctx)
		}()
	}
	close(gate)
	for i := 0; i < 3; i++ {
		if err := <-startErrs; err != nil {
			t.Fatalf("server Start failed: %v", err)
		}
	}

	// All 3 nodes must form a complete 2-peer mesh on the very first attempt.
	waitUntilWithin(t, "all 3 simultaneous-start nodes reach 2 peers without retry", 10*time.Second, func() bool {
		return srvs[0].PeerCount() == 2 && srvs[1].PeerCount() == 2 && srvs[2].PeerCount() == 2
	})

	for i, srv := range srvs {
		for j, other := range srvs {
			if i == j {
				continue
			}
			if !srv.Host().ConnManager().IsProtected(other.PeerID(), PeerProtectionTag) {
				t.Fatalf("node %d missing PeerProtectionTag for node %d", i, j)
			}
		}
	}
}

func TestJitteredDialIntervalBoundsAndDistribution(t *testing.T) {
	t.Parallel()

	base := 5 * time.Second
	if got := JitteredDialInterval(0, 0); got != 0 {
		t.Fatalf("base=0 => %v, want 0", got)
	}
	if got := JitteredDialInterval(base, -1); got != 4*time.Second {
		t.Fatalf("unit=-1 => %v, want 4s", got)
	}
	if got := JitteredDialInterval(base, 0); got != 5*time.Second {
		t.Fatalf("unit=0 => %v, want 5s", got)
	}
	if got := JitteredDialInterval(base, 1); got != 6*time.Second {
		t.Fatalf("unit=+1 => %v, want 6s", got)
	}
	if got := JitteredDialInterval(base, -99); got != 4*time.Second {
		t.Fatalf("unit=-99 clamp => %v, want 4s", got)
	}
	if got := JitteredDialInterval(base, 99); got != 6*time.Second {
		t.Fatalf("unit=+99 clamp => %v, want 6s", got)
	}
	if got := JitteredDialInterval(time.Microsecond, -1); got != time.Millisecond {
		t.Fatalf("sub-ms floor => %v, want 1ms", got)
	}

	minWant := 4 * time.Second
	maxWant := 6 * time.Second
	distinct := make(map[time.Duration]struct{})
	for i := 0; i < 200; i++ {
		d := RandomDialLoopInterval(base)
		if d < minWant || d > maxWant {
			t.Fatalf("RandomDialLoopInterval(%v) = %v outside [%v, %v]", base, d, minWant, maxWant)
		}
		distinct[d] = struct{}{}
	}
	if len(distinct) < 50 {
		t.Fatalf("RandomDialLoopInterval produced too few distinct values: %d", len(distinct))
	}
}

func TestSimultaneousDialSupersededStreamExitsPromptlyUnderPongFlood(t *testing.T) {
	t.Parallel()
	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()

	lowKey, highKey := orderedKeyPair(t)
	clk := common.NewMockClock(time.Unix(1_750_000_000, 0))

	gotAppMsg := make(chan string, 4)
	waitReadProto := p2p.Protocol{
		Name:    "eth",
		Version: 61,
		Length:  9,
		Run: func(pr p2p.Peer, rw p2p.MsgReadWriter) error {
			for {
				msg, err := rw.ReadMsg()
				if err != nil {
					return err
				}
				gotAppMsg <- fmt.Sprintf("inbound=%v:%s", pr.Inbound(), string(msg.Payload))
			}
		},
	}

	srvHigh := startTestServer(ctx, t, ServerConfig{
		Key:              highKey,
		Name:             "high",
		Protocols:        []p2p.Protocol{waitReadProto},
		DisableDHT:       true,
		Clock:            clk,
		DialLoopInterval: time.Hour,
	})

	lowHost := newRawSecp256k1Host(t, lowKey)
	outStreamCh := make(chan network.Stream, 1)
	lowHost.SetStreamHandler(EthStreamProtocolID, func(s network.Stream) {
		doRawHandshake(t, s, lowKey, "low-raw")
		outStreamCh <- s
	})

	lowAddr := fmt.Sprintf("%s/p2p/%s", lowHost.Addrs()[0].String(), lowHost.ID().String())
	if err := srvHigh.AddPeer(lowAddr); err != nil {
		t.Fatalf("AddPeer: %v", err)
	}

	var outStream network.Stream
	select {
	case outStream = <-outStreamCh:
	case <-time.After(5 * time.Second):
		t.Fatal("timed out waiting for srvHigh outbound stream")
	}
	defer outStream.Reset()

	waitUntilWithin(t, "srvHigh admits outbound peer", 3*time.Second, func() bool {
		peers := srvHigh.Peers()
		return len(peers) == 1 && !peers[0].Inbound
	})

	// Continuously flood Pong control frames on the losing outbound stream so
	// readLoop keeps looping between reads. CloseRead must still retire readLoop
	// immediately instead of letting SetReadDeadline re-arm for 30s.
	stopFlood := make(chan struct{})
	floodDone := make(chan struct{})
	go func() {
		defer close(floodDone)
		pong := p2p.Msg{Code: p2p.PongMsgCode, Payload: p2p.EmptyListRLP}
		for {
			select {
			case <-stopFlood:
				return
			default:
				_ = outStream.SetWriteDeadline(time.Now().Add(200 * time.Millisecond))
				if err := WriteStreamFrame(outStream, pong, HandshakePayloadCap); err != nil {
					return
				}
				time.Sleep(time.Millisecond)
			}
		}
	}()
	defer func() {
		close(stopFlood)
		<-floodDone
	}()

	// Open the winning inbound stream on the SAME shared Yamux connection.
	highAI, err := peer.AddrInfoFromString(srvHigh.ListenAddr())
	if err != nil {
		t.Fatal(err)
	}
	start := time.Now()
	inStream, err := lowHost.NewStream(ctx, highAI.ID, EthStreamProtocolID)
	if err != nil {
		t.Fatalf("lowHost NewStream: %v", err)
	}
	defer inStream.Reset()
	doRawHandshake(t, inStream, lowKey, "low-raw")

	// The losing stream must receive DiscAlreadyConnected and the winning stream
	// must become active promptly (well under StreamReadTimeout).
	if got := readDiscOrNextFromStream(t, outStream); got != p2p.DiscAlreadyConnected {
		t.Fatalf("superseded outbound stream DiscReason = %v, want %v", got, p2p.DiscAlreadyConnected)
	}
	if err := WriteStreamFrame(inStream, p2p.Msg{
		Code:    p2p.BaseProtocolLength,
		Payload: []byte("prompt-winner"),
	}, p2p.MaxMsgSize); err != nil {
		t.Fatalf("write on winning inbound stream: %v", err)
	}
	select {
	case got := <-gotAppMsg:
		if got != "inbound=true:prompt-winner" {
			t.Fatalf("received %q, want %q", got, "inbound=true:prompt-winner")
		}
	case <-time.After(2 * time.Second):
		t.Fatal("replacement inbound stream stalled waiting for superseded readLoop under Pong flood")
	}
	if elapsed := time.Since(start); elapsed >= 2*time.Second {
		t.Fatalf("superseded retirement took %v, want <2s", elapsed)
	}
}

func TestSimultaneousDialHostileDiscAlreadyConnectedTriggersBackoff(t *testing.T) {
	t.Parallel()
	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()

	clk := common.NewMockClock(time.Unix(1_750_000_000, 0))
	srv := startTestServer(ctx, t, ServerConfig{
		Key:              mustKey(t),
		Name:             "dialer",
		DisableDHT:       true,
		Clock:            clk,
		DialLoopInterval: time.Hour,
	})

	// Hostile listener that never connects back and always replies DiscAlreadyConnected.
	hostileKey := mustKey(t)
	hostileHost := newRawSecp256k1Host(t, hostileKey)
	hostileHost.SetStreamHandler(EthStreamProtocolID, func(s network.Stream) {
		rejectStreamWithReason(s, p2p.DiscAlreadyConnected)
	})

	hostileAddr := fmt.Sprintf("%s/p2p/%s", hostileHost.Addrs()[0].String(), hostileHost.ID().String())
	if err := srv.AddPeer(hostileAddr); err != nil {
		t.Fatalf("AddPeer: %v", err)
	}

	// Must record a dial failure/cooldown so a hostile listener cannot stay at
	// FailCount=0 and get redialed on every tick.
	waitUntilWithin(t, "hostile DiscAlreadyConnected listener placed in dial cooldown", 3*time.Second, func() bool {
		st, cooling := srv.dialCooldownFor(hostileHost.ID())
		return cooling && st.failCount >= 1
	})
}

func TestSimultaneousDialDisconnectingBadPeerCannotEscapePenalty(t *testing.T) {
	t.Parallel()
	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()

	lowKey, highKey := orderedKeyPair(t)
	clk := common.NewMockClock(time.Unix(1_750_000_000, 0))

	// Hold the protocol Run callback so we can deterministically fire Disconnect(DiscUselessPeer)
	// before defer removes the peer, then attempt an inbound supersede within the 5s window.
	peerCh := make(chan p2p.Peer, 1)
	releaseRun := make(chan struct{})
	proto := p2p.Protocol{
		Name:    "eth",
		Version: 61,
		Length:  9,
		Run: func(pr p2p.Peer, _ p2p.MsgReadWriter) error {
			select {
			case peerCh <- pr:
			default:
			}
			<-releaseRun
			return p2p.DiscUselessPeer
		},
	}

	srvHigh := startTestServer(ctx, t, ServerConfig{
		Key:              highKey,
		Name:             "high",
		Protocols:        []p2p.Protocol{proto},
		DisableDHT:       true,
		Clock:            clk,
		DialLoopInterval: time.Hour,
	})

	lowHost := newRawSecp256k1Host(t, lowKey)
	outCh := make(chan network.Stream, 1)
	lowHost.SetStreamHandler(EthStreamProtocolID, func(s network.Stream) {
		doRawHandshake(t, s, lowKey, "low-raw")
		outCh <- s
	})

	lowAddr := fmt.Sprintf("%s/p2p/%s", lowHost.Addrs()[0].String(), lowHost.ID().String())
	if err := srvHigh.AddPeer(lowAddr); err != nil {
		t.Fatalf("AddPeer: %v", err)
	}
	outStream := <-outCh
	defer outStream.Reset()

	var p p2p.Peer
	select {
	case p = <-peerCh:
	case <-time.After(3 * time.Second):
		t.Fatal("timed out waiting for peer admission")
	}

	// Mark peer disconnecting with a bad-peer reason while still in s.peers.
	p.Disconnect(p2p.DiscUselessPeer)

	// Attempting to supersede while disconnecting must be rejected by canInboundSupersedeLocked.
	srvHigh.mu.RLock()
	existing := srvHigh.peers[lowKey.NodeID()]
	canSupersede := srvHigh.canInboundSupersedeLocked(existing, lowKey.NodeID(), clk.Now())
	srvHigh.mu.RUnlock()
	if canSupersede {
		t.Fatal("canInboundSupersedeLocked allowed superseding a disconnecting peer")
	}

	close(releaseRun)

	// Bad-peer cooldown must be recorded.
	waitUntilWithin(t, "bad-peer dial failure recorded", 3*time.Second, func() bool {
		st, cooling := srvHigh.dialCooldownFor(lowHost.ID())
		return cooling && st.failCount >= 1
	})
}

func TestSimultaneousDialSupersededStreamUnblocksStalledWriteLoop(t *testing.T) {
	t.Parallel()
	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()

	lowKey, highKey := orderedKeyPair(t)
	clk := common.NewMockClock(time.Unix(1_750_000_000, 0))

	gotAppMsg := make(chan string, 4)
	waitReadProto := p2p.Protocol{
		Name:    "eth",
		Version: 61,
		Length:  9,
		Run: func(pr p2p.Peer, rw p2p.MsgReadWriter) error {
			for {
				msg, err := rw.ReadMsg()
				if err != nil {
					return err
				}
				gotAppMsg <- fmt.Sprintf("inbound=%v:%s", pr.Inbound(), string(msg.Payload))
			}
		},
	}

	srvHigh := startTestServer(ctx, t, ServerConfig{
		Key:              highKey,
		Name:             "high",
		Protocols:        []p2p.Protocol{waitReadProto},
		DisableDHT:       true,
		Clock:            clk,
		DialLoopInterval: time.Hour,
	})

	lowHost := newRawSecp256k1Host(t, lowKey)
	outStreamCh := make(chan network.Stream, 1)
	lowHost.SetStreamHandler(EthStreamProtocolID, func(s network.Stream) {
		doRawHandshake(t, s, lowKey, "low-raw")
		outStreamCh <- s
	})

	lowAddr := fmt.Sprintf("%s/p2p/%s", lowHost.Addrs()[0].String(), lowHost.ID().String())
	if err := srvHigh.AddPeer(lowAddr); err != nil {
		t.Fatalf("AddPeer: %v", err)
	}
	outStream := <-outStreamCh
	defer outStream.Reset()

	waitUntilWithin(t, "srvHigh admits outbound peer", 3*time.Second, func() bool {
		return srvHigh.PeerCount() == 1
	})

	// Grab the existing outbound peer and saturate its write path / hold writeMu
	// while triggering supersede to exercise the contended TryLock -> stream.Reset()
	// fallback path without stalling on StreamWriteTimeout (20s).
	srvHigh.mu.RLock()
	existing := srvHigh.peers[lowKey.NodeID()]
	srvHigh.mu.RUnlock()
	if existing == nil {
		t.Fatal("expected existing outbound peer")
	}

	// Queue a write while holding writeMu briefly so TryLock fails inside closeStreamOnly,
	// then release writeMu once closeStreamOnly has executed the Reset() branch.
	existing.writeMu.Lock()
	go func() {
		<-existing.tg.Context().Done()
		existing.writeMu.Unlock()
	}()

	highAI, err := peer.AddrInfoFromString(srvHigh.ListenAddr())
	if err != nil {
		t.Fatal(err)
	}
	start := time.Now()
	inStream, err := lowHost.NewStream(ctx, highAI.ID, EthStreamProtocolID)
	if err != nil {
		t.Fatalf("lowHost NewStream: %v", err)
	}
	defer inStream.Reset()
	doRawHandshake(t, inStream, lowKey, "low-raw")

	// Winning inbound stream must activate promptly over the preserved shared Yamux conn.
	if err := WriteStreamFrame(inStream, p2p.Msg{
		Code:    p2p.BaseProtocolLength,
		Payload: []byte("unblocked-winner"),
	}, p2p.MaxMsgSize); err != nil {
		t.Fatalf("write on winning inbound stream: %v", err)
	}
	select {
	case got := <-gotAppMsg:
		if got != "inbound=true:unblocked-winner" {
			t.Fatalf("received %q, want %q", got, "inbound=true:unblocked-winner")
		}
	case <-time.After(2 * time.Second):
		t.Fatal("replacement inbound stream stalled behind contended writeMu")
	}
	if elapsed := time.Since(start); elapsed >= 2*time.Second {
		t.Fatalf("contended supersede took %v, want <2s", elapsed)
	}
}

func TestSimultaneousDialLegacyPeerInteropHighIDKeepsFirstStream(t *testing.T) {
	t.Parallel()

	t.Run("highID-v1-does-not-supersede-against-non-tiebreak-peer", func(t *testing.T) {
		t.Parallel()
		ctx, cancel := context.WithCancel(context.Background())
		defer cancel()

		lowKey, highKey := orderedKeyPair(t)
		clk := common.NewMockClock(time.Unix(1_750_000_000, 0))

		gotAppMsg := make(chan string, 4)
		waitReadProto := p2p.Protocol{
			Name:    "eth",
			Version: 61,
			Length:  9,
			Run: func(pr p2p.Peer, rw p2p.MsgReadWriter) error {
				for {
					msg, err := rw.ReadMsg()
					if err != nil {
						return err
					}
					gotAppMsg <- fmt.Sprintf("inbound=%v:%s", pr.Inbound(), string(msg.Payload))
				}
			},
		}

		srvHigh := startTestServer(ctx, t, ServerConfig{
			Key:              highKey,
			Name:             "v1-high",
			Protocols:        []p2p.Protocol{waitReadProto},
			DisableDHT:       true,
			Clock:            clk,
			DialLoopInterval: time.Hour,
		})

		// Legacy go-zenon-style peer: does NOT advertise TieBreakProtocolID.
		legacyLow := newLegacyRawSecp256k1Host(t, lowKey)
		outStreamCh := make(chan network.Stream, 1)
		legacyLow.SetStreamHandler(EthStreamProtocolID, func(s network.Stream) {
			doRawHandshake(t, s, lowKey, "go-zenon-low")
			outStreamCh <- s
		})

		lowAddr := fmt.Sprintf("%s/p2p/%s", legacyLow.Addrs()[0].String(), legacyLow.ID().String())
		if err := srvHigh.AddPeer(lowAddr); err != nil {
			t.Fatalf("AddPeer: %v", err)
		}

		var outStream network.Stream
		select {
		case outStream = <-outStreamCh:
		case <-time.After(5 * time.Second):
			t.Fatal("timed out waiting for srvHigh outbound stream")
		}
		defer outStream.Reset()

		waitUntilWithin(t, "srvHigh admits outbound legacy peer", 3*time.Second, func() bool {
			peers := srvHigh.Peers()
			return len(peers) == 1 && !peers[0].Inbound
		})

		// Legacy peer's concurrent dial now opens an inbound stream within the grace
		// window. Because legacyLow does not advertise TieBreakProtocolID, srvHigh
		// must reject the duplicate inbound stream and keep its outbound stream
		// alive (matching go-zenon's first-wins duplicate handling).
		highAI, err := peer.AddrInfoFromString(srvHigh.ListenAddr())
		if err != nil {
			t.Fatal(err)
		}
		dupIn, err := legacyLow.NewStream(ctx, highAI.ID, EthStreamProtocolID)
		if err != nil {
			t.Fatalf("legacyLow NewStream: %v", err)
		}
		defer dupIn.Reset()
		if got := readDiscOrNextFromStream(t, dupIn); got != p2p.DiscAlreadyConnected {
			t.Fatalf("duplicate inbound from legacy peer DiscReason = %v, want %v", got, p2p.DiscAlreadyConnected)
		}

		// The original outbound stream must remain active and deliver messages.
		if err := WriteStreamFrame(outStream, p2p.Msg{
			Code:    p2p.BaseProtocolLength,
			Payload: []byte("legacy-kept-outbound"),
		}, p2p.MaxMsgSize); err != nil {
			t.Fatalf("write on surviving outbound stream: %v", err)
		}
		select {
		case got := <-gotAppMsg:
			if got != "inbound=false:legacy-kept-outbound" {
				t.Fatalf("received %q, want %q", got, "inbound=false:legacy-kept-outbound")
			}
		case <-time.After(3 * time.Second):
			t.Fatal("surviving outbound stream did not deliver message")
		}
		if peers := srvHigh.Peers(); len(peers) != 1 || peers[0].Inbound {
			t.Fatalf("srvHigh peers = %+v, want 1 outbound peer", peers)
		}
	})

	t.Run("staggered-simultaneous-dial-against-first-wins-legacy-peer", func(t *testing.T) {
		t.Parallel()

		type caseSpec struct {
			name        string
			v1Higher    bool
			legacyDelay time.Duration
		}
		cases := []caseSpec{
			{name: "v1-high-simultaneous", v1Higher: true, legacyDelay: 0},
			{name: "v1-high-legacy-after-15ms", v1Higher: true, legacyDelay: 15 * time.Millisecond},
			{name: "v1-high-legacy-after-50ms", v1Higher: true, legacyDelay: 50 * time.Millisecond},
			{name: "v1-low-simultaneous", v1Higher: false, legacyDelay: 0},
			{name: "v1-low-legacy-after-15ms", v1Higher: false, legacyDelay: 15 * time.Millisecond},
		}

		for _, tc := range cases {
			tc := tc
			t.Run(tc.name, func(t *testing.T) {
				t.Parallel()
				ctx, cancel := context.WithCancel(context.Background())
				defer cancel()

				lowKey, highKey := orderedKeyPair(t)
				v1Key, legacyKey := lowKey, highKey
				if tc.v1Higher {
					v1Key, legacyKey = highKey, lowKey
				}

				readyV1 := make(chan activeSession, 4)
				srvV1 := startTestServer(ctx, t, ServerConfig{
					Key:              v1Key,
					Name:             "v1",
					Protocols:        []p2p.Protocol{exchangeProto(readyV1)},
					DisableDHT:       true,
					DialLoopInterval: time.Hour,
				})

				// Emulate go-zenon's exact first-wins adoption semantics (no tie-breaker):
				// complete ProtoHandshake, adopt the first stream, reset any later stream.
				legacyHost := newLegacyRawSecp256k1Host(t, legacyKey)
				var legacyMu sync.Mutex
				var legacyAdopted network.Stream
				legacyReady := make(chan struct{}, 1)
				runLegacyStream := func(st network.Stream) {
					_ = st.SetDeadline(time.Now().Add(5 * time.Second))
					hs := p2p.ProtoHandshake{
						Version:    p2p.BaseProtocolVersion,
						Name:       "go-zenon",
						Caps:       []p2p.Cap{{Name: "eth", Version: 61}},
						ListenPort: 35995,
						ID:         legacyKey.NodeID(),
					}
					wErrCh := make(chan error, 1)
					go func() {
						wErrCh <- WriteStreamFrame(st, p2p.Msg{
							Code:    p2p.HandshakeMsgCode,
							Payload: p2p.EncodeProtoHandshake(hs),
						}, HandshakePayloadCap)
					}()
					msg, rErr := ReadStreamFrame(st, HandshakePayloadCap)
					wErr := <-wErrCh
					_ = st.SetDeadline(time.Time{})
					if rErr != nil || wErr != nil || msg.Code != p2p.HandshakeMsgCode {
						_ = st.Reset()
						return
					}
					legacyMu.Lock()
					if legacyAdopted != nil {
						legacyMu.Unlock()
						_ = st.Reset()
						return
					}
					legacyAdopted = st
					legacyMu.Unlock()

					if err := WriteStreamFrame(st, p2p.Msg{
						Code:    p2p.BaseProtocolLength,
						Payload: []byte("hello"),
					}, p2p.MaxMsgSize); err != nil {
						_ = st.Reset()
						return
					}
					if _, err := ReadStreamFrame(st, p2p.MaxMsgSize); err != nil {
						_ = st.Reset()
						return
					}
					select {
					case legacyReady <- struct{}{}:
					default:
					}
					for {
						if _, err := ReadStreamFrame(st, p2p.MaxMsgSize); err != nil {
							return
						}
					}
				}
				legacyHost.SetStreamHandler(EthStreamProtocolID, runLegacyStream)
				t.Cleanup(func() {
					legacyMu.Lock()
					st := legacyAdopted
					legacyMu.Unlock()
					if st != nil {
						_ = st.Reset()
					}
				})

				v1AI, err := peer.AddrInfoFromString(srvV1.ListenAddr())
				if err != nil {
					t.Fatal(err)
				}
				legacyAI := peer.AddrInfo{ID: legacyHost.ID(), Addrs: legacyHost.Addrs()}

				gate := make(chan struct{})
				go func() {
					<-gate
					_ = srvV1.dialAddrInfo(ctx, legacyAI)
				}()
				go func() {
					<-gate
					if tc.legacyDelay > 0 {
						time.Sleep(tc.legacyDelay)
					}
					if err := legacyHost.Connect(ctx, *v1AI); err != nil {
						return
					}
					st, err := legacyHost.NewStream(ctx, v1AI.ID, EthStreamProtocolID)
					if err != nil {
						return
					}
					runLegacyStream(st)
				}()
				close(gate)

				select {
				case <-readyV1:
				case <-time.After(5 * time.Second):
					t.Fatalf("v1 did not establish bidirectional session against legacy peer (peers=%d)", srvV1.PeerCount())
				}
				select {
				case <-legacyReady:
				case <-time.After(5 * time.Second):
					t.Fatal("legacy peer did not establish bidirectional session")
				}

				waitUntilWithin(t, "v1 settles at 1 peer with no in-flight handshakes", 3*time.Second, func() bool {
					srvV1.mu.RLock()
					ok := len(srvV1.peers) == 1 && len(srvV1.inFlightHandshakes) == 0 && len(srvV1.outboundHandshaking) == 0
					srvV1.mu.RUnlock()
					return ok
				})
			})
		}
	})
}

func TestSimultaneousDialReuseportPreservesListenPortForNAT(t *testing.T) {
	t.Parallel()
	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()

	srvA := startTestServer(ctx, t, ServerConfig{
		Key:              mustKey(t),
		Name:             "nat-a",
		DisableDHT:       true,
		DialLoopInterval: time.Hour,
	})
	srvB := startTestServer(ctx, t, ServerConfig{
		Key:              mustKey(t),
		Name:             "nat-b",
		DisableDHT:       true,
		DialLoopInterval: time.Hour,
	})

	if err := srvA.AddPeer(srvB.ListenAddr()); err != nil {
		t.Fatalf("AddPeer: %v", err)
	}
	waitUntilWithin(t, "srvA connects to srvB", 3*time.Second, func() bool {
		return srvA.PeerCount() == 1 && srvB.PeerCount() == 1
	})

	listenPort := ""
	for _, a := range srvA.Host().Addrs() {
		if p, err := a.ValueForProtocol(ma.P_TCP); err == nil {
			listenPort = p
			break
		}
	}
	if listenPort == "" {
		t.Fatalf("srvA missing TCP listen port in %v", srvA.Host().Addrs())
	}

	conns := srvA.Host().Network().ConnsToPeer(srvB.PeerID())
	if len(conns) == 0 {
		t.Fatal("expected at least one libp2p connection from srvA to srvB")
	}
	matchedListenPort := false
	for _, c := range conns {
		if c.Stat().Direction != network.DirOutbound {
			continue
		}
		localPort, err := c.LocalMultiaddr().ValueForProtocol(ma.P_TCP)
		if err == nil && localPort == listenPort {
			matchedListenPort = true
			break
		}
	}
	if !matchedListenPort {
		t.Fatalf("outbound connection did not reuse listen port %s (required for go-libp2p NAT observedaddrs discovery); conns=%v", listenPort, conns)
	}
}

func TestIsSimultaneousOpenDialErrClassification(t *testing.T) {
	t.Parallel()

	wrapDialErr := func(cause error) error {
		return fmt.Errorf("failed to dial: %w", &swarm.DialError{
			DialErrors: []swarm.TransportError{{Cause: cause}},
		})
	}

	cases := []struct {
		name string
		err  error
		want bool
	}{
		{
			name: "nil",
			err:  nil,
			want: false,
		},
		{
			name: "noise-short-message-in-dial-error",
			err:  wrapDialErr(fmt.Errorf("failed to negotiate security protocol: error reading handshake message: noise: message is too short")),
			want: true,
		},
		{
			name: "eof-during-security-negotiation",
			err:  wrapDialErr(fmt.Errorf("failed to negotiate security protocol: error reading handshake message: %w", io.EOF)),
			want: true,
		},
		{
			name: "unexpected-eof-during-security-negotiation",
			err:  wrapDialErr(fmt.Errorf("failed to negotiate security protocol: %w", io.ErrUnexpectedEOF)),
			want: true,
		},
		{
			name: "econnreset-during-security-negotiation",
			err:  wrapDialErr(fmt.Errorf("failed to negotiate security protocol: %w", syscall.ECONNRESET)),
			want: true,
		},
		{
			name: "deadline-exceeded-during-security-negotiation",
			err:  wrapDialErr(fmt.Errorf("failed to negotiate security protocol: %w", context.DeadlineExceeded)),
			want: false,
		},
		{
			name: "canceled-during-security-negotiation",
			err:  wrapDialErr(fmt.Errorf("failed to negotiate security protocol: %w", context.Canceled)),
			want: false,
		},
		{
			name: "peer-id-mismatch",
			err:  wrapDialErr(fmt.Errorf("failed to negotiate security protocol: %w", sec.ErrPeerIDMismatch{Expected: "a", Actual: "b"})),
			want: false,
		},
		{
			name: "invalid-handshake-signature",
			err:  wrapDialErr(errors.New("failed to negotiate security protocol: handshake signature invalid")),
			want: false,
		},
		{
			name: "protocols-not-supported",
			err:  wrapDialErr(errors.New("failed to negotiate security protocol: protocols not supported")),
			want: false,
		},
		{
			name: "connection-refused",
			err:  wrapDialErr(errors.New("dial tcp 127.0.0.1:35995: connect: connection refused")),
			want: false,
		},
		{
			name: "raw-eof-outside-security-negotiation",
			err:  wrapDialErr(io.EOF),
			want: false,
		},
	}

	for _, tc := range cases {
		tc := tc
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			if got := isSimultaneousOpenDialErr(tc.err); got != tc.want {
				t.Fatalf("isSimultaneousOpenDialErr(%v) = %v, want %v", tc.err, got, tc.want)
			}
		})
	}
}

func TestWaitIdentifyWaitsForDelayedTieBreakPushAndFastPathsLegacyPeer(t *testing.T) {
	t.Parallel()

	t.Run("delayed-tiebreak-push-after-stale-initial-identify", func(t *testing.T) {
		t.Parallel()
		ctx, cancel := context.WithCancel(context.Background())
		defer cancel()

		srv := startTestServer(ctx, t, ServerConfig{
			Key:              mustKey(t),
			Name:             "receiver",
			DisableDHT:       true,
			DialLoopInterval: time.Hour,
		})

		// Start a remote host with neither TieBreakProtocolID nor EthStreamProtocolID
		// registered yet, so initial Identify completes with a stale startup snapshot.
		remoteKey := mustKey(t)
		remoteHost := newLegacyRawSecp256k1Host(t, remoteKey)

		srvAI, err := peer.AddrInfoFromString(srv.ListenAddr())
		if err != nil {
			t.Fatal(err)
		}
		if err := remoteHost.Connect(ctx, *srvAI); err != nil {
			t.Fatalf("remoteHost.Connect: %v", err)
		}

		var conn network.Conn
		waitUntilWithin(t, "srv sees remote conn", 3*time.Second, func() bool {
			conns := srv.Host().Network().ConnsToPeer(remoteHost.ID())
			if len(conns) > 0 {
				conn = conns[0]
				return true
			}
			return false
		})

		// Wait until initial Identify finishes so Peerstore holds the stale
		// snapshot (no TieBreakProtocolID and no EthStreamProtocolID).
		idHost, ok := srv.Host().(interface{ IDService() identify.IDService })
		if !ok || idHost.IDService() == nil {
			t.Fatal("host missing IDService")
		}
		select {
		case <-idHost.IDService().IdentifyWait(conn):
		case <-time.After(3 * time.Second):
			t.Fatal("timed out waiting for initial IdentifyWait")
		}
		if srv.peerHasTieBreaker(remoteHost.ID()) {
			t.Fatal("precondition: remoteHost should not advertise TieBreakProtocolID yet")
		}

		// Start waitIdentifyForTieBreaker, then register TieBreakProtocolID on
		// remoteHost so it emits IdentifyPush while waitIdentifyForTieBreaker
		// is waiting.
		start := time.Now()
		done := make(chan struct{})
		go func() {
			defer close(done)
			srv.waitIdentifyForTieBreaker(conn, remoteHost.ID())
		}()

		time.Sleep(25 * time.Millisecond)
		remoteHost.SetStreamHandler(TieBreakProtocolID, func(st network.Stream) { _ = st.Reset() })
		remoteHost.SetStreamHandler(EthStreamProtocolID, func(st network.Stream) { _ = st.Reset() })

		select {
		case <-done:
		case <-time.After(2 * time.Second):
			t.Fatal("waitIdentifyForTieBreaker did not return after IdentifyPush")
		}
		if elapsed := time.Since(start); elapsed >= identifyTieBreakWait {
			t.Fatalf("waitIdentifyForTieBreaker took %v (>= %v timeout), expected event-driven wake-up on IdentifyPush", elapsed, identifyTieBreakWait)
		}
		if !srv.peerHasTieBreaker(remoteHost.ID()) {
			t.Fatal("waitIdentifyForTieBreaker returned without observing delayed TieBreakProtocolID IdentifyPush")
		}
	})

	t.Run("delayed-tiebreak-push-via-waitIdentifyForPeer", func(t *testing.T) {
		t.Parallel()
		ctx, cancel := context.WithCancel(context.Background())
		defer cancel()

		srv := startTestServer(ctx, t, ServerConfig{
			Key:              mustKey(t),
			Name:             "receiver-peer",
			DisableDHT:       true,
			DialLoopInterval: time.Hour,
		})

		remoteKey := mustKey(t)
		remoteHost := newLegacyRawSecp256k1Host(t, remoteKey)

		srvAI, err := peer.AddrInfoFromString(srv.ListenAddr())
		if err != nil {
			t.Fatal(err)
		}
		if err := remoteHost.Connect(ctx, *srvAI); err != nil {
			t.Fatalf("remoteHost.Connect: %v", err)
		}

		var conn network.Conn
		waitUntilWithin(t, "srv sees remote conn", 3*time.Second, func() bool {
			conns := srv.Host().Network().ConnsToPeer(remoteHost.ID())
			if len(conns) > 0 {
				conn = conns[0]
				return true
			}
			return false
		})
		idHost := srv.Host().(interface{ IDService() identify.IDService })
		select {
		case <-idHost.IDService().IdentifyWait(conn):
		case <-time.After(3 * time.Second):
			t.Fatal("timed out waiting for initial IdentifyWait")
		}

		start := time.Now()
		done := make(chan struct{})
		go func() {
			defer close(done)
			srv.waitIdentifyForPeer(ctx, remoteHost.ID())
		}()

		time.Sleep(25 * time.Millisecond)
		remoteHost.SetStreamHandler(TieBreakProtocolID, func(st network.Stream) { _ = st.Reset() })
		remoteHost.SetStreamHandler(EthStreamProtocolID, func(st network.Stream) { _ = st.Reset() })

		select {
		case <-done:
		case <-time.After(2 * time.Second):
			t.Fatal("waitIdentifyForPeer did not return after IdentifyPush")
		}
		if elapsed := time.Since(start); elapsed >= identifyTieBreakWait {
			t.Fatalf("waitIdentifyForPeer took %v (>= %v timeout), expected event-driven wake-up on IdentifyPush", elapsed, identifyTieBreakWait)
		}
		if !srv.peerHasTieBreaker(remoteHost.ID()) {
			t.Fatal("waitIdentifyForPeer returned without observing delayed TieBreakProtocolID IdentifyPush")
		}
	})

	t.Run("legacy-peer-with-eth-protocol-fast-paths-without-timeout", func(t *testing.T) {
		t.Parallel()
		ctx, cancel := context.WithCancel(context.Background())
		defer cancel()

		srv := startTestServer(ctx, t, ServerConfig{
			Key:              mustKey(t),
			Name:             "receiver-legacy",
			DisableDHT:       true,
			DialLoopInterval: time.Hour,
		})

		legacyKey := mustKey(t)
		legacyHost := newLegacyRawSecp256k1Host(t, legacyKey)
		legacyHost.SetStreamHandler(EthStreamProtocolID, func(st network.Stream) { _ = st.Reset() })

		srvAI, err := peer.AddrInfoFromString(srv.ListenAddr())
		if err != nil {
			t.Fatal(err)
		}
		if err := legacyHost.Connect(ctx, *srvAI); err != nil {
			t.Fatalf("legacyHost.Connect: %v", err)
		}

		var conn network.Conn
		waitUntilWithin(t, "srv sees legacy conn and EthStreamProtocolID", 3*time.Second, func() bool {
			conns := srv.Host().Network().ConnsToPeer(legacyHost.ID())
			if len(conns) == 0 {
				return false
			}
			conn = conns[0]
			return peerIdentifyProtocolsReady(srv.Host(), legacyHost.ID())
		})

		start := time.Now()
		srv.waitIdentifyForTieBreaker(conn, legacyHost.ID())
		elapsed := time.Since(start)
		if elapsed >= identifyTieBreakWait/2 {
			t.Fatalf("legacy peer waitIdentifyForTieBreaker took %v, want fast path (<%v)", elapsed, identifyTieBreakWait/2)
		}
		if srv.peerHasTieBreaker(legacyHost.ID()) {
			t.Fatal("legacyHost should not report TieBreakProtocolID")
		}
	})
}

// NewStream adds EthStreamProtocolID to the Peerstore itself, so a dial has to
// wait for the marker before it opens the stream.
func TestDialWaitsForDelayedTieBreakMarkerBeforeOpeningStream(t *testing.T) {
	t.Parallel()
	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()

	srv := startTestServer(ctx, t, ServerConfig{Key: mustKey(t), Name: "dialer", DisableDHT: true, DialLoopInterval: time.Hour})
	remote := newLegacyRawSecp256k1Host(t, mustKey(t))
	markerKnown := make(chan bool, 1)
	// Accept the eth protocol without advertising it, like a peer whose startup
	// snapshot is stale.
	isEth := func(p lp2pproto.ID) bool { return p == EthStreamProtocolID }
	remote.Mux().AddHandlerWithFunc("/test/unadvertised-eth", isEth, func(_ lp2pproto.ID, rwc io.ReadWriteCloser) error {
		select {
		case markerKnown <- srv.peerHasTieBreaker(remote.ID()):
		default:
		}
		return rwc.Close()
	})

	go func() { _ = srv.AddPeer(fmt.Sprintf("%s/p2p/%s", remote.Addrs()[0], remote.ID())) }()
	waitUntilWithin(t, "dial to connect", 3*time.Second, func() bool {
		return len(remote.Network().ConnsToPeer(srv.PeerID())) > 0
	})
	time.Sleep(100 * time.Millisecond)
	remote.SetStreamHandler(TieBreakProtocolID, func(st network.Stream) { _ = st.Reset() })

	select {
	case known := <-markerKnown:
		if !known {
			t.Fatal("stream opened before the delayed TieBreakProtocolID arrived")
		}
	case <-time.After(3 * time.Second):
		t.Fatal("no stream was opened")
	}
}

// Without the marker two current nodes take each other for legacy peers, and
// simultaneous dials between them can lose both sessions again.
func TestTieBreakMarkerIsAdvertised(t *testing.T) {
	t.Parallel()
	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()
	srv := startTestServer(ctx, t, ServerConfig{Key: mustKey(t), Name: "marker", DisableDHT: true, DialLoopInterval: time.Hour})
	if !slices.Contains(srv.Host().Mux().Protocols(), TieBreakProtocolID) {
		t.Fatalf("%s is not registered, so identify does not advertise it", TieBreakProtocolID)
	}
}

// A legacy peer keeps the stream it opened first, so our own dial must stand
// down while that handshake is in flight.
func TestOutboundYieldsToLegacyInboundHandshake(t *testing.T) {
	t.Parallel()
	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()
	srv := startTestServer(ctx, t, ServerConfig{Key: mustKey(t), Name: "v1", DisableDHT: true, DialLoopInterval: time.Hour})

	legacyKey := mustKey(t)
	legacy := newLegacyRawSecp256k1Host(t, legacyKey)
	handshake := make(chan struct{}, 1)
	legacy.SetStreamHandler(EthStreamProtocolID, func(st network.Stream) {
		if n, _ := st.Read(make([]byte, 1)); n > 0 {
			handshake <- struct{}{}
		}
	})
	if err := srv.Host().Connect(ctx, peer.AddrInfo{ID: legacy.ID(), Addrs: legacy.Addrs()}); err != nil {
		t.Fatal(err)
	}
	stream, err := srv.Host().NewStream(ctx, legacy.ID(), EthStreamProtocolID)
	if err != nil {
		t.Fatal(err)
	}
	srv.mu.Lock()
	srv.inFlightHandshakes[legacy.ID()] = struct{}{}
	srv.mu.Unlock()

	done := make(chan setupOutcome, 1)
	go func() {
		done <- srv.setupStream(stream, legacy.ID(), legacyKey.NodeID(), stream.Conn().RemoteMultiaddr(), "", true, false, nil)
	}()
	select {
	case got := <-done:
		if got != setupAlreadyConnected {
			t.Fatalf("setupStream = %v, want setupAlreadyConnected", got)
		}
	case <-handshake:
		t.Fatal("sent a handshake while the legacy peer's own handshake was in flight")
	case <-time.After(5 * time.Second):
		t.Fatal("setupStream did not return")
	}
}
