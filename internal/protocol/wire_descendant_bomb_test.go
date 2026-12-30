package protocol_test

import (
	"bytes"
	"errors"
	"fmt"
	"strings"
	"testing"

	"github.com/zenon-network/go-zenon-v1/internal/codec/rlp"
	"github.com/zenon-network/go-zenon-v1/internal/nom"
	"github.com/zenon-network/go-zenon-v1/internal/protocol"
)

// blockWithDescendantPayload returns the RLP of an otherwise valid
// AccountBlock whose DescendantBlocks list payload is payload, verbatim.
func blockWithDescendantPayload(t *testing.T, payload []byte) []byte {
	t.Helper()
	enc, err := (&nom.AccountBlock{Version: 1, ChainIdentifier: 3}).EncodeRLP()
	if err != nil {
		t.Fatalf("EncodeRLP: %v", err)
	}
	inner, _, err := rlp.SplitList(enc)
	if err != nil {
		t.Fatalf("SplitList: %v", err)
	}
	rem := inner
	for i := 0; i < 12; i++ {
		if _, _, rem, err = rlp.Split(rem); err != nil {
			t.Fatalf("Split field %d: %v", i, err)
		}
	}
	head := inner[:len(inner)-len(rem)]
	_, _, tail, err := rlp.Split(rem)
	if err != nil {
		t.Fatalf("Split descendant list: %v", err)
	}
	body := append([]byte(nil), head...)
	body = rlp.AppendList(body, payload)
	body = append(body, tail...)
	return rlp.AppendList(nil, body)
}

// allocBytesPerOp returns the heap bytes f allocates per call. testing.Benchmark
// averages over many calls, so allocation by other goroutines (the GC, test
// goroutines still winding down) is spread thin instead of landing on one
// sample. Callers check f's result once, outside, because a failed benchmark
// reports zero bytes.
func allocBytesPerOp(t *testing.T, f func()) int64 {
	t.Helper()
	res := testing.Benchmark(func(b *testing.B) {
		b.ReportAllocs()
		for i := 0; i < b.N; i++ {
			f()
		}
	})
	if res.N <= 0 {
		t.Fatal("allocation benchmark did not run")
	}
	return res.AllocedBytesPerOp()
}

// TestWireRejectsDescendantBombWithBoundedAllocation covers #32 / LUP-166 at
// the peer entry points that decode AccountBlocks: TxMsg (gossip), and
// NewBlockMsg / BlocksMsg (DetailedMomentum). A message just under the 10 MiB
// cap whose block carries a DescendantBlocks list of empty child lists (0xc0,
// each a malformed block) made the pre-#32 decoder allocate about 3.6 GiB
// before rejecting it.
//
// Each message is first built around a block with one valid child, through
// the same builders; that control must decode and deliver the child. So the
// bomb, which differs from it only in the descendant payload, reaches the
// descendant decoder and is not rejected by the envelope around it.
//
// Not parallel, so no parallel test in this package runs during its
// allocation measurements.
func TestWireRejectsDescendantBombWithBoundedAllocation(t *testing.T) {
	momEnc, err := (&nom.Momentum{Version: 1, ChainIdentifier: 3, Height: 2}).EncodeRLP()
	if err != nil {
		t.Fatalf("Momentum.EncodeRLP: %v", err)
	}
	detailed := func(block []byte) []byte {
		return rlp.AppendList(nil, append(append([]byte(nil), momEnc...), rlp.AppendList(nil, block)...))
	}

	child := &nom.AccountBlock{Version: 1, ChainIdentifier: 3, Height: 7, Data: []byte("control child")}
	child.Hash[0] = 0xc4
	childEnc, err := child.EncodeRLP()
	if err != nil {
		t.Fatalf("child EncodeRLP: %v", err)
	}
	control := blockWithDescendantPayload(t, childEnc)
	// Leave room for the momentum and the three enclosing list headers.
	bomb := blockWithDescendantPayload(t, bytes.Repeat([]byte{0xc0}, protocol.MaxMessageSize-len(momEnc)-1024))

	cases := []struct {
		name   string
		wrap   func(block []byte) []byte                 // builds the message around one AccountBlock
		decode func([]byte) ([]*nom.AccountBlock, error) // returns the message's top-level blocks
	}{
		{"TxMsg", func(b []byte) []byte { return rlp.AppendList(nil, b) }, protocol.DecodeTxMsg},
		{"NewBlockMsg", detailed, func(b []byte) ([]*nom.AccountBlock, error) {
			nb, err := protocol.DecodeNewBlockMsg(b)
			return nb.AccountBlocks, err
		}},
		{"BlocksMsg", func(b []byte) []byte { return rlp.AppendList(nil, detailed(b)) }, func(b []byte) ([]*nom.AccountBlock, error) {
			dms, err := protocol.DecodeBlocksMsg(b)
			if err != nil {
				return nil, err
			}
			if len(dms) != 1 {
				return nil, fmt.Errorf("%d detailed momenta, want 1", len(dms))
			}
			return dms[0].AccountBlocks, nil
		}},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			blocks, err := tc.decode(tc.wrap(control))
			if err != nil {
				t.Fatalf("control: %v", err)
			}
			if len(blocks) != 1 || len(blocks[0].DescendantBlocks) != 1 {
				t.Fatalf("control: decoded %d blocks; want 1 block with 1 descendant", len(blocks))
			}
			if got, err := blocks[0].DescendantBlocks[0].EncodeRLP(); err != nil || !bytes.Equal(got, childEnc) {
				t.Fatalf("control: decoded child differs from the one sent (err %v)", err)
			}

			msg := tc.wrap(bomb)
			if len(msg) > protocol.MaxMessageSize {
				t.Fatalf("payload %d bytes exceeds MaxMessageSize", len(msg))
			}
			// Deterministic outcome first: the benchmark below only measures.
			// The empty first child fails as truncated.
			_, err = tc.decode(msg)
			if !errors.Is(err, protocol.ErrInvalidWirePayload) || !strings.Contains(err.Error(), rlp.ErrTruncated.Error()) {
				t.Fatalf("err = %v, want ErrInvalidWirePayload caused by %v", err, rlp.ErrTruncated)
			}
			// Measured: about 1-1.3 KiB, independent of the child count.
			const limit = 64 << 10
			alloc := allocBytesPerOp(t, func() { _, _ = tc.decode(msg) })
			t.Logf("%d-byte payload, %d bytes/op", len(msg), alloc)
			if alloc > limit {
				t.Fatalf("decoding %d-byte payload allocated %d bytes/op, want <= %d", len(msg), alloc, limit)
			}
		})
	}
}
