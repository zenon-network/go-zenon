package main

import (
	"bufio"
	"bytes"
	"encoding/binary"
	"errors"
	"io"
	"net"
	"runtime"
	"testing"
	"time"
)

func buildRawWSFrame(fin bool, rsv, opcode byte, maskKey *[4]byte, payload []byte) []byte {
	var out bytes.Buffer
	b0 := (rsv & 0x70) | (opcode & 0x0F)
	if fin {
		b0 |= 0x80
	}
	out.WriteByte(b0)

	maskBit := byte(0)
	if maskKey != nil {
		maskBit = 0x80
	}
	n := len(payload)
	switch {
	case n < 126:
		out.WriteByte(maskBit | byte(n))
	case n < 65536:
		out.WriteByte(maskBit | 126)
		var b [2]byte
		binary.BigEndian.PutUint16(b[:], uint16(n))
		out.Write(b[:])
	default:
		out.WriteByte(maskBit | 127)
		var b [8]byte
		binary.BigEndian.PutUint64(b[:], uint64(n))
		out.Write(b[:])
	}
	if maskKey != nil {
		out.Write(maskKey[:])
		masked := make([]byte, n)
		for i, v := range payload {
			masked[i] = v ^ maskKey[i&3]
		}
		out.Write(masked)
	} else {
		out.Write(payload)
	}
	return out.Bytes()
}

func buildRawWSHeader64(fin bool, opcode byte, declaredLen uint64) []byte {
	var hdr [10]byte
	hdr[0] = opcode & 0x0F
	if fin {
		hdr[0] |= 0x80
	}
	hdr[1] = 127
	binary.BigEndian.PutUint64(hdr[2:], declaredLen)
	return hdr[:]
}

// decodeClientFrame parses a single masked client-to-server RFC 6455 frame (for verifying pong echoes).
func decodeClientFrame(t *testing.T, raw []byte) (opcode byte, payload []byte) {
	t.Helper()
	if len(raw) < 6 {
		t.Fatalf("client frame too short (%d bytes)", len(raw))
	}
	opcode = raw[0] & 0x0F
	if raw[1]&0x80 == 0 {
		t.Fatalf("expected masked client frame")
	}
	plen := int(raw[1] & 0x7F)
	off := 2
	switch plen {
	case 126:
		plen = int(binary.BigEndian.Uint16(raw[off : off+2]))
		off += 2
	case 127:
		plen = int(binary.BigEndian.Uint64(raw[off : off+8]))
		off += 8
	}
	mask := raw[off : off+4]
	off += 4
	if len(raw) < off+plen {
		t.Fatalf("client frame truncated: have %d need %d", len(raw), off+plen)
	}
	payload = make([]byte, plen)
	for i := 0; i < plen; i++ {
		payload[i] = raw[off+i] ^ mask[i&3]
	}
	return opcode, payload
}

func TestWSReadMessageRejectsMSBAndOversizedFrames(t *testing.T) {
	// Pin the exact default cap (15 MiB) so multiplying wsMaxMessageSize cannot slip past tests.
	if wsMaxMessageSize != 15*1024*1024 {
		t.Fatalf("wsMaxMessageSize = %d, want %d (15 MiB)", wsMaxMessageSize, 15*1024*1024)
	}

	t.Run("64bit_length_msb_all_ones", func(t *testing.T) {
		raw := buildRawWSHeader64(true, 0x1, ^uint64(0))
		_, err := wsReadMessage(io.Discard, bufio.NewReader(bytes.NewReader(raw)))
		if !errors.Is(err, errWSProtocolError) {
			t.Fatalf("MSB=1 (^uint64(0)) err = %v, want errWSProtocolError", err)
		}
	})

	t.Run("64bit_length_msb_min", func(t *testing.T) {
		raw := buildRawWSHeader64(true, 0x1, 1<<63)
		_, err := wsReadMessage(io.Discard, bufio.NewReader(bytes.NewReader(raw)))
		if !errors.Is(err, errWSProtocolError) {
			t.Fatalf("MSB=1 (1<<63) err = %v, want errWSProtocolError", err)
		}
	})

	t.Run("single_frame_exceeds_default_cap", func(t *testing.T) {
		raw := buildRawWSHeader64(true, 0x1, wsMaxMessageSize+1)
		_, err := wsReadMessage(io.Discard, bufio.NewReader(bytes.NewReader(raw)))
		if !errors.Is(err, errWSFrameTooBig) {
			t.Fatalf("single frame > max err = %v, want errWSFrameTooBig", err)
		}
	})

	t.Run("continuation_exceeds_cumulative_cap", func(t *testing.T) {
		var wire bytes.Buffer
		wire.Write(buildRawWSFrame(false, 0, 0x1, nil, bytes.Repeat([]byte("a"), 60)))
		wire.Write(buildRawWSFrame(true, 0, 0x0, nil, bytes.Repeat([]byte("b"), 41)))
		_, err := wsReadMessageWithLimit(io.Discard, bufio.NewReader(&wire), 100)
		if !errors.Is(err, errWSFrameTooBig) {
			t.Fatalf("continuation > cumulative cap err = %v, want errWSFrameTooBig", err)
		}
	})

	t.Run("continuation_exact_cap_and_125b_ping_echo", func(t *testing.T) {
		var wire bytes.Buffer
		var pong bytes.Buffer
		pingPayload := bytes.Repeat([]byte("p"), 125)
		wire.Write(buildRawWSFrame(false, 0, 0x1, nil, bytes.Repeat([]byte("a"), 1)))
		// Interleaved max-size (125B) ping must be echoed verbatim in a pong frame.
		wire.Write(buildRawWSFrame(true, 0, 0x9, nil, pingPayload))
		wire.Write(buildRawWSFrame(true, 0, 0x0, nil, bytes.Repeat([]byte("b"), 99)))
		got, err := wsReadMessageWithLimit(&pong, bufio.NewReader(&wire), 100)
		if err != nil {
			t.Fatalf("exact cap continuation err = %v, want nil", err)
		}
		want := append([]byte("a"), bytes.Repeat([]byte("b"), 99)...)
		if !bytes.Equal(got, want) {
			t.Fatalf("payload len=%d mismatch", len(got))
		}
		op, pongBody := decodeClientFrame(t, pong.Bytes())
		if op != 0xA || !bytes.Equal(pongBody, pingPayload) {
			t.Fatalf("pong frame = (op=0x%x, len=%d), want (0xA, exact 125B ping payload)", op, len(pongBody))
		}
	})

	t.Run("close_frame_returns_eof", func(t *testing.T) {
		// Append a valid text frame after close so ignoring close frames fails the test.
		raw := append(
			buildRawWSFrame(true, 0, 0x8, nil, []byte{0x03, 0xe8}),
			buildRawWSFrame(true, 0, 0x1, nil, []byte("after-close"))...,
		)
		_, err := wsReadMessage(io.Discard, bufio.NewReader(bytes.NewReader(raw)))
		if !errors.Is(err, io.EOF) {
			t.Fatalf("close frame err = %v, want io.EOF", err)
		}
	})

	t.Run("protocol_violations", func(t *testing.T) {
		mask := [4]byte{0x12, 0x34, 0x56, 0x78}
		cases := []struct {
			name string
			raw  []byte
		}{
			{"rsv1_nonzero", buildRawWSFrame(true, 0x40, 0x1, nil, []byte("x"))},
			{"rsv2_nonzero", buildRawWSFrame(true, 0x20, 0x1, nil, []byte("x"))},
			{"rsv3_nonzero", buildRawWSFrame(true, 0x10, 0x1, nil, []byte("x"))},
			{"masked_server_frame", buildRawWSFrame(true, 0, 0x1, &mask, []byte("x"))},
			{"fragmented_ping", buildRawWSFrame(false, 0, 0x9, nil, []byte("x"))},
			{"oversized_ping", buildRawWSFrame(true, 0, 0x9, nil, make([]byte, 126))},
			{"stray_continuation", buildRawWSFrame(true, 0, 0x0, nil, []byte("x"))},
			{"nested_data_in_fragment", append(
				buildRawWSFrame(false, 0, 0x1, nil, []byte("a")),
				buildRawWSFrame(true, 0, 0x1, nil, []byte("b"))...,
			)},
			{"unsupported_data_opcode", buildRawWSFrame(true, 0, 0x3, nil, []byte("x"))},
			{"unsupported_control_opcode", buildRawWSFrame(true, 0, 0xB, nil, nil)},
		}
		for _, tc := range cases {
			t.Run(tc.name, func(t *testing.T) {
				_, err := wsReadMessage(io.Discard, bufio.NewReader(bytes.NewReader(tc.raw)))
				if !errors.Is(err, errWSProtocolError) {
					t.Fatalf("%s err = %v, want errWSProtocolError", tc.name, err)
				}
			})
		}
	})

	t.Run("multi_chunk_payload_reassembly", func(t *testing.T) {
		// Exceed wsReadChunkBytes (32 KiB) across multiple chunk iterations.
		want := make([]byte, wsReadChunkBytes*2+777)
		for i := range want {
			want[i] = byte((i*31 + 17) & 0xFF)
		}
		raw := buildRawWSFrame(true, 0, 0x2, nil, want)
		got, err := wsReadMessage(io.Discard, bufio.NewReader(bytes.NewReader(raw)))
		if err != nil {
			t.Fatalf("multi-chunk err = %v", err)
		}
		if !bytes.Equal(got, want) {
			t.Fatalf("multi-chunk payload mismatch")
		}
	})

	t.Run("truncation_at_chunk_boundary_and_after_header_returns_unexpected_eof", func(t *testing.T) {
		// 0 bytes after non-zero header
		rawEmpty := buildRawWSHeader64(true, 0x1, 10)
		if _, err := wsReadMessage(io.Discard, bufio.NewReader(bytes.NewReader(rawEmpty))); !errors.Is(err, io.ErrUnexpectedEOF) {
			t.Fatalf("truncation right after header err = %v, want io.ErrUnexpectedEOF", err)
		}
		// Exactly 1 chunk (32 KiB) present out of 64 KiB declared
		rawBoundary := append(buildRawWSHeader64(true, 0x2, wsReadChunkBytes*2), make([]byte, wsReadChunkBytes)...)
		if _, err := wsReadMessage(io.Discard, bufio.NewReader(bytes.NewReader(rawBoundary))); !errors.Is(err, io.ErrUnexpectedEOF) {
			t.Fatalf("truncation at chunk boundary err = %v, want io.ErrUnexpectedEOF", err)
		}
		// Control frame with declared payload length 5 and 0 payload bytes
		if _, err := wsReadMessage(io.Discard, bufio.NewReader(bytes.NewReader([]byte{0x89, 5}))); !errors.Is(err, io.ErrUnexpectedEOF) {
			t.Fatalf("truncated ping payload err = %v, want io.ErrUnexpectedEOF", err)
		}
		// Stream ending right after 126/127 length markers or mid-fragment
		for _, tc := range []struct {
			name string
			raw  []byte
		}{
			{"after_len126_marker", []byte{0x81, 126}},
			{"after_len127_marker", []byte{0x81, 127}},
			{"mid_fragment_eof", buildRawWSFrame(false, 0, 0x1, nil, []byte("part1"))},
		} {
			if _, err := wsReadMessage(io.Discard, bufio.NewReader(bytes.NewReader(tc.raw))); !errors.Is(err, io.ErrUnexpectedEOF) {
				t.Fatalf("%s err = %v, want io.ErrUnexpectedEOF", tc.name, err)
			}
		}
	})

	t.Run("truncated_max_frame_avoids_full_preallocation", func(t *testing.T) {
		// Declare a full 15 MiB frame but provide only 100 payload bytes before EOF.
		raw := append(buildRawWSHeader64(true, 0x1, wsMaxMessageSize), bytes.Repeat([]byte("z"), 100)...)
		var before, after runtime.MemStats
		runtime.ReadMemStats(&before)
		_, err := wsReadMessage(io.Discard, bufio.NewReader(bytes.NewReader(raw)))
		runtime.ReadMemStats(&after)
		if !errors.Is(err, io.ErrUnexpectedEOF) {
			t.Fatalf("truncated 15 MiB frame err = %v, want io.ErrUnexpectedEOF", err)
		}
		// Incremental chunked reading must allocate far less than the declared 15 MiB.
		if allocDelta := after.TotalAlloc - before.TotalAlloc; allocDelta > 1<<20 {
			t.Fatalf("truncated 15 MiB frame allocated %d bytes, want < 1 MiB", allocDelta)
		}
	})
}

func TestSubscribeMomentumsPropagatesProtocolErrorsAfterFirstHash(t *testing.T) {
	validMomentumMsg := []byte(`{"jsonrpc":"2.0","method":"ledger.subscription","params":{"subscription":"sub1","result":[{"hash":"` +
		"aaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaa" + `","height":2}]}}`)

	serveFakeWS := func(t *testing.T, frames ...[]byte) string {
		t.Helper()
		ln, err := net.Listen("tcp", "127.0.0.1:0")
		if err != nil {
			t.Fatalf("listen: %v", err)
		}
		t.Cleanup(func() { _ = ln.Close() })
		go func() {
			conn, err := ln.Accept()
			if err != nil {
				return
			}
			defer conn.Close()
			br := bufio.NewReader(conn)
			for {
				line, err := br.ReadString('\n')
				if err != nil || line == "\r\n" || line == "\n" {
					break
				}
			}
			_, _ = conn.Write([]byte("HTTP/1.1 101 Switching Protocols\r\nUpgrade: websocket\r\nConnection: Upgrade\r\nSec-WebSocket-Accept: dummy\r\n\r\n"))
			// Drain client's subscribe frame.
			var hdr [2]byte
			if _, err := io.ReadFull(br, hdr[:]); err == nil {
				plen := int(hdr[1] & 0x7F)
				if plen == 126 {
					var b [2]byte
					_, _ = io.ReadFull(br, b[:])
					plen = int(binary.BigEndian.Uint16(b[:]))
				}
				_, _ = io.CopyN(io.Discard, br, int64(4+plen))
			}
			for _, f := range frames {
				if _, err := conn.Write(f); err != nil {
					return
				}
			}
		}()
		return ln.Addr().String()
	}

	for _, tc := range []struct {
		name     string
		badFrame []byte
		wantErr  error
	}{
		{"length_2p64_minus_1", buildRawWSHeader64(true, 0x1, ^uint64(0)), errWSProtocolError},
		{"length_15mib_plus_1", buildRawWSHeader64(true, 0x1, wsMaxMessageSize+1), errWSFrameTooBig},
		{"rsv1_set", buildRawWSFrame(true, 0x40, 0x1, nil, []byte("bad")), errWSProtocolError},
	} {
		t.Run(tc.name, func(t *testing.T) {
			addr := serveFakeWS(t,
				buildRawWSFrame(true, 0, 0x1, nil, validMomentumMsg),
				tc.badFrame,
			)
			cli := &RPCClient{WSAddr: addr}
			hashes, err := cli.SubscribeMomentums(2, 2*time.Second)
			if !errors.Is(err, tc.wantErr) {
				t.Fatalf("SubscribeMomentums(%s) = (hashes=%v, err=%v), want %v", tc.name, hashes, err, tc.wantErr)
			}
		})
	}

	t.Run("clean_close_after_first_hash_still_returns_hashes", func(t *testing.T) {
		addr := serveFakeWS(t,
			buildRawWSFrame(true, 0, 0x1, nil, validMomentumMsg),
			buildRawWSFrame(true, 0, 0x8, nil, []byte{0x03, 0xe8}),
		)
		cli := &RPCClient{WSAddr: addr}
		hashes, err := cli.SubscribeMomentums(2, 2*time.Second)
		if err != nil || len(hashes) != 1 {
			t.Fatalf("clean close after 1 hash = (hashes=%v, err=%v), want 1 hash and nil error", hashes, err)
		}
	})
}
