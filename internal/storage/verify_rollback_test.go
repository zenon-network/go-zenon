package storage

import (
	"context"
	"encoding/binary"
	"errors"
	"fmt"
	"math/rand/v2"
	"testing"

	"github.com/zenon-network/go-zenon-v1/internal/types"
)

func TestValidatePatchBytesParityWithDecodePatch(t *testing.T) {
	p := NewPatch()
	p.Put([]byte("a"), []byte("1"))
	p.Delete([]byte("b"))
	p.Put([]byte("c"), []byte{})
	p.Put([]byte("dd"), []byte("value-dd"))
	validDump := p.Dump()

	validCases := []struct {
		name string
		raw  []byte
	}{
		{"nil_empty", nil},
		{"zero_len", []byte{}},
		{"valid_mixed", validDump},
	}
	for _, tc := range validCases {
		if err := ValidatePatchBytes(tc.raw); err != nil {
			t.Fatalf("%s: ValidatePatchBytes = %v, want nil", tc.name, err)
		}
		if _, err := DecodePatch(tc.raw); err != nil {
			t.Fatalf("%s: DecodePatch = %v, want nil", tc.name, err)
		}
	}

	// Construct malformed payloads covering every DecodePatch error path.
	dupKey := append([]byte{patchTagDelete, 1, 'a'}, []byte{patchTagDelete, 1, 'a'}...)
	outOfOrder := append([]byte{patchTagDelete, 1, 'b'}, []byte{patchTagDelete, 1, 'a'}...)
	nonMinimalKeyLen := []byte{patchTagDelete, 0x81, 0x00, 'a'}
	nonMinimalValLen := []byte{patchTagPut, 1, 'a', 0x81, 0x00, 'v'}
	truncatedKey := []byte{patchTagDelete, 5, 'a', 'b'}
	truncatedVal := []byte{patchTagPut, 1, 'a', 4, 'x', 'y'}
	badTag := []byte{0x02, 1, 'a'}
	truncatedUvarint := []byte{patchTagDelete, 0x80}

	invalidCases := []struct {
		name string
		raw  []byte
	}{
		{"bad_tag", badTag},
		{"truncated_uvarint", truncatedUvarint},
		{"non_minimal_key_len", nonMinimalKeyLen},
		{"non_minimal_val_len", nonMinimalValLen},
		{"truncated_key", truncatedKey},
		{"truncated_val", truncatedVal},
		{"duplicate_key", dupKey},
		{"out_of_order_key", outOfOrder},
	}
	for _, tc := range invalidCases {
		errV := ValidatePatchBytes(tc.raw)
		_, errD := DecodePatch(tc.raw)
		if !errors.Is(errV, ErrCorruptPatch) {
			t.Fatalf("%s: ValidatePatchBytes = %v, want ErrCorruptPatch", tc.name, errV)
		}
		if !errors.Is(errD, ErrCorruptPatch) {
			t.Fatalf("%s: DecodePatch = %v, want ErrCorruptPatch", tc.name, errD)
		}
	}
}

func TestValidatePatchBytesRandomizedParity(t *testing.T) {
	rng := rand.New(rand.NewPCG(0x5eed1234, 0x9abcdef0))

	// Valid patches + single-byte mutations / truncations / random blobs.
	for i := 0; i < 2000; i++ {
		var raw []byte
		switch i % 4 {
		case 0:
			// Valid random patch.
			p := NewPatch()
			n := rng.IntN(8)
			for j := 0; j < n; j++ {
				k := make([]byte, 1+rng.IntN(16))
				for b := range k {
					k[b] = byte(rng.UintN(256))
				}
				if rng.IntN(2) == 0 {
					p.Delete(k)
				} else {
					v := make([]byte, rng.IntN(24))
					for b := range v {
						v[b] = byte(rng.UintN(256))
					}
					p.Put(k, v)
				}
			}
			raw = p.Dump()
		case 1:
			// Mutated valid patch (flip byte, truncate, or append).
			p := NewPatch()
			p.Put([]byte("alpha"), []byte("123"))
			p.Delete([]byte("beta"))
			p.Put([]byte("gamma"), []byte("4567"))
			raw = append([]byte(nil), p.Dump()...)
			switch rng.IntN(3) {
			case 0:
				idx := rng.IntN(len(raw))
				raw[idx] ^= byte(1 + rng.IntN(255))
			case 1:
				raw = raw[:rng.IntN(len(raw))]
			case 2:
				raw = append(raw, byte(rng.UintN(256)))
			}
		default:
			// Arbitrary random byte slice.
			raw = make([]byte, rng.IntN(48))
			for b := range raw {
				raw[b] = byte(rng.UintN(256))
			}
		}

		errV := ValidatePatchBytes(raw)
		_, errD := DecodePatch(raw)
		if (errV == nil) != (errD == nil) {
			t.Fatalf("case %d: parity mismatch for %x: ValidatePatchBytes=%v DecodePatch=%v", i, raw, errV, errD)
		}
		if errV != nil && !errors.Is(errV, ErrCorruptPatch) {
			t.Fatalf("case %d: ValidatePatchBytes=%v, want ErrCorruptPatch", i, errV)
		}
	}
}

func FuzzValidatePatchBytesParityWithDecodePatch(f *testing.F) {
	p := NewPatch()
	p.Put([]byte("a"), []byte("1"))
	p.Delete([]byte("b"))
	f.Add([]byte(nil))
	f.Add(p.Dump())
	f.Add([]byte{patchTagDelete, 0x81, 0x00, 'a'})
	f.Add([]byte{patchTagPut, 1, 'a', 4, 'x'})

	f.Fuzz(func(t *testing.T, raw []byte) {
		errV := ValidatePatchBytes(raw)
		_, errD := DecodePatch(raw)
		if (errV == nil) != (errD == nil) {
			t.Fatalf("parity mismatch for %x: ValidatePatchBytes=%v DecodePatch=%v", raw, errV, errD)
		}
	})
}

func TestVersionedStoreVerifyRollbackRange(t *testing.T) {
	makeStore := func(t *testing.T, heights uint64, limit uint64) (*MemEngine, *VersionedStore) {
		t.Helper()
		eng := NewMemEngine()
		opts := DefaultVersionedOptions()
		opts.RollbackLimit = limit
		s, err := NewVersionedStore(eng, opts)
		if err != nil {
			t.Fatalf("NewVersionedStore: %v", err)
		}
		t.Cleanup(func() { _ = s.Close() })
		for h := uint64(1); h <= heights; h++ {
			p := NewPatch()
			p.Put([]byte(fmt.Sprintf("k-%04d", h)), []byte(fmt.Sprintf("v-%04d", h)))
			var hash types.Hash
			binary.BigEndian.PutUint64(hash[24:], h)
			if err := s.Add(h, hash, p); err != nil {
				t.Fatalf("Add(%d): %v", h, err)
			}
		}
		return eng, s
	}

	t.Run("valid_full_and_partial_and_noop", func(t *testing.T) {
		_, s := makeStore(t, 12, 0)
		if err := s.VerifyRollbackRange(context.Background(), 12); err != nil {
			t.Fatalf("noop VerifyRollbackRange(12): %v", err)
		}
		if err := s.VerifyRollbackRange(context.Background(), 5); err != nil {
			t.Fatalf("VerifyRollbackRange(5): %v", err)
		}
		if err := s.VerifyRollbackRange(context.Background(), 1); err != nil {
			t.Fatalf("VerifyRollbackRange(1): %v", err)
		}
		if err := s.VerifyRollbackRange(context.Background(), 0); err != nil {
			t.Fatalf("VerifyRollbackRange(0): %v", err)
		}
		if err := s.VerifyRollbackRange(context.Background(), 13); !errors.Is(err, ErrHeightMismatch) {
			t.Fatalf("VerifyRollbackRange(13) = %v, want ErrHeightMismatch", err)
		}
	})

	t.Run("respects_finality_watermark", func(t *testing.T) {
		_, s := makeStore(t, 10, 0)
		s.SetFinalizedHeight(6)
		if err := s.VerifyRollbackRange(context.Background(), 6); err != nil {
			t.Fatalf("VerifyRollbackRange(6) at watermark 6: %v", err)
		}
		if err := s.VerifyRollbackRange(context.Background(), 5); !errors.Is(err, ErrBelowFinalizedHeight) {
			t.Fatalf("VerifyRollbackRange(5) below watermark 6 = %v, want ErrBelowFinalizedHeight", err)
		}
	})

	t.Run("rollback_limit_exact_boundary", func(t *testing.T) {
		_, s := makeStore(t, 12, 5)
		// Heights 8..12 rollback patches and 7..12 hash meta retained => target 7 valid, target 6 pruned.
		if err := s.VerifyRollbackRange(context.Background(), 7); err != nil {
			t.Fatalf("VerifyRollbackRange(7) at RollbackLimit=5: %v", err)
		}
		if err := s.VerifyRollbackRange(context.Background(), 6); !errors.Is(err, ErrNotFound) {
			t.Fatalf("VerifyRollbackRange(6) beyond RollbackLimit=5 = %v, want ErrNotFound", err)
		}
	})

	t.Run("missing_and_corrupt_rollback_patch", func(t *testing.T) {
		eng, s := makeStore(t, 10, 0)
		_ = s.Close()

		b := eng.NewBatch()
		rk := makeHeightKey(PrefixRollback, 6)
		_ = b.Delete(rk[:])
		_ = b.Commit(false)
		_ = b.Close()

		reopened, err := NewVersionedStore(eng, DefaultVersionedOptions())
		if err != nil {
			t.Fatalf("reopen after delete: %v", err)
		}
		// Target 6 only needs patches 7..10 -> valid.
		if err := reopened.VerifyRollbackRange(context.Background(), 6); err != nil {
			_ = reopened.Close()
			t.Fatalf("VerifyRollbackRange(6): %v", err)
		}
		// Target 5 needs patch 6 -> ErrNotFound.
		if err := reopened.VerifyRollbackRange(context.Background(), 5); !errors.Is(err, ErrNotFound) {
			_ = reopened.Close()
			t.Fatalf("VerifyRollbackRange(5) missing patch 6 = %v, want ErrNotFound", err)
		}
		_ = reopened.Close()

		// Corrupt patch 6 with invalid wire bytes -> ErrCorruptPatch.
		b2 := eng.NewBatch()
		_ = b2.Set(rk[:], []byte{0xff, 0x01})
		_ = b2.Commit(false)
		_ = b2.Close()

		reopened2, err := NewVersionedStore(eng, DefaultVersionedOptions())
		if err != nil {
			t.Fatalf("reopen after corrupt: %v", err)
		}
		defer func() { _ = reopened2.Close() }()
		if err := reopened2.VerifyRollbackRange(context.Background(), 5); !errors.Is(err, ErrCorruptPatch) {
			t.Fatalf("VerifyRollbackRange(5) corrupt patch 6 = %v, want ErrCorruptPatch", err)
		}
	})

	t.Run("missing_and_corrupt_height_hash_meta", func(t *testing.T) {
		eng, s := makeStore(t, 10, 0)
		_ = s.Close()

		b := eng.NewBatch()
		hk := makeHeightHashMetaKey(7)
		_ = b.Delete(hk[:])
		_ = b.Commit(false)
		_ = b.Close()

		reopened, err := NewVersionedStore(eng, DefaultVersionedOptions())
		if err != nil {
			t.Fatalf("reopen after delete hash meta: %v", err)
		}
		// Target 8 only needs hash metadata for 8..9 -> valid.
		if err := reopened.VerifyRollbackRange(context.Background(), 8); err != nil {
			_ = reopened.Close()
			t.Fatalf("VerifyRollbackRange(8): %v", err)
		}
		// Target 7 needs hash metadata for 7..9 -> ErrNotFound.
		if err := reopened.VerifyRollbackRange(context.Background(), 7); !errors.Is(err, ErrNotFound) {
			_ = reopened.Close()
			t.Fatalf("VerifyRollbackRange(7) missing hash meta 7 = %v, want ErrNotFound", err)
		}
		_ = reopened.Close()

		// Corrupt hash meta at height 7 with wrong length -> ErrInvalidHashLength.
		b2 := eng.NewBatch()
		_ = b2.Set(hk[:], []byte{0x01, 0x02, 0x03})
		_ = b2.Commit(false)
		_ = b2.Close()

		reopened2, err := NewVersionedStore(eng, DefaultVersionedOptions())
		if err != nil {
			t.Fatalf("reopen after corrupt hash meta: %v", err)
		}
		defer func() { _ = reopened2.Close() }()
		if err := reopened2.VerifyRollbackRange(context.Background(), 7); !errors.Is(err, types.ErrInvalidHashLength) {
			t.Fatalf("VerifyRollbackRange(7) bad hash meta len = %v, want ErrInvalidHashLength", err)
		}
	})

	t.Run("canceled_context_and_closed_store", func(t *testing.T) {
		_, s := makeStore(t, 5, 0)
		ctx, cancel := context.WithCancel(context.Background())
		cancel()
		if err := s.VerifyRollbackRange(ctx, 1); !errors.Is(err, context.Canceled) {
			t.Fatalf("canceled VerifyRollbackRange = %v, want context.Canceled", err)
		}
		if err := s.Close(); err != nil {
			t.Fatalf("Close: %v", err)
		}
		if err := s.VerifyRollbackRange(context.Background(), 1); !errors.Is(err, ErrClosed) {
			t.Fatalf("closed VerifyRollbackRange = %v, want ErrClosed", err)
		}
	})

	t.Run("with_check_receives_exact_adjacent_hashes_and_stops_on_error", func(t *testing.T) {
		_, s := makeStore(t, 6, 0)
		var seen []uint64
		if err := s.VerifyRollbackRangeWithCheck(context.Background(), 0, func(height uint64, curHash, prevHash types.Hash, rawPatch []byte) error {
			seen = append(seen, height)
			var wantCur, wantPrev types.Hash
			binary.BigEndian.PutUint64(wantCur[24:], height)
			if height > 1 {
				binary.BigEndian.PutUint64(wantPrev[24:], height-1)
			}
			if curHash != wantCur || prevHash != wantPrev {
				t.Fatalf("height %d: hashes=(%s,%s) want (%s,%s)", height, curHash, prevHash, wantCur, wantPrev)
			}
			if len(rawPatch) == 0 {
				t.Fatalf("height %d: unexpected empty patch", height)
			}
			return nil
		}); err != nil {
			t.Fatalf("VerifyRollbackRangeWithCheck(0): %v", err)
		}
		if len(seen) != 6 || seen[0] != 1 || seen[5] != 6 {
			t.Fatalf("seen heights = %v, want [1..6]", seen)
		}

		sentinel := errors.New("reject height 4")
		var stoppedAt []uint64
		err := s.VerifyRollbackRangeWithCheck(context.Background(), 2, func(height uint64, _, _ types.Hash, _ []byte) error {
			stoppedAt = append(stoppedAt, height)
			if height == 4 {
				return sentinel
			}
			return nil
		})
		if !errors.Is(err, sentinel) {
			t.Fatalf("VerifyRollbackRangeWithCheck err = %v, want %v", err, sentinel)
		}
		if len(stoppedAt) != 2 || stoppedAt[0] != 3 || stoppedAt[1] != 4 {
			t.Fatalf("stoppedAt = %v, want [3 4]", stoppedAt)
		}
	})
}
