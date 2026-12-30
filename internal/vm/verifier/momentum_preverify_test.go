package verifier

import (
	"errors"
	"fmt"
	"reflect"
	"slices"
	"testing"

	"github.com/zenon-network/go-zenon-v1/internal/chain"
	"github.com/zenon-network/go-zenon-v1/internal/nom"
	"github.com/zenon-network/go-zenon-v1/internal/storage"
	"github.com/zenon-network/go-zenon-v1/internal/types"
	"github.com/zenon-network/go-zenon-v1/internal/vm/vmerr"
)

// preverifyFixtureMomentum returns a correctly hashed and signed momentum of
// the given version whose every ComputeHash input is non-zero: non-empty Data,
// two Content headers and, for Version >= 2, non-zero next prices.
func preverifyFixtureMomentum(version uint64) *nom.Momentum {
	m := &nom.Momentum{
		Version:         version,
		ChainIdentifier: 3,
		PreviousHash:    types.Hash{0xa1, 0xa2, 0xa3},
		Height:          42,
		TimestampUnix:   1_700_000_123,
		Data:            []byte{0xde, 0xad, 0xbe, 0xef},
		Content: nom.MomentumContent{
			{Address: types.Address{0x01}, HashHeight: types.HashHeight{Hash: types.Hash{0x11}, Height: 7}},
			{Address: types.Address{0x02}, HashHeight: types.HashHeight{Hash: types.Hash{0x22}, Height: 9}},
		},
		ChangesHash: types.Hash{0xc3, 0xc4},
	}
	if version >= 2 {
		m.NextFusionPrice = 1_234
		m.NextWorkPrice = 5_678
	}
	signMomentum(m, makeKeypair(0x84))
	return m
}

// mustPreverifyValid preverifies m and asserts both verdicts were cached as
// valid and that the cached path accepts the untouched momentum.
func mustPreverifyValid(t *testing.T, m *nom.Momentum) *PreverifiedMomentum {
	t.Helper()
	pm := PreverifyMomentum(m)
	if pm.ValidMask&(PreverifyHash|PreverifySig) != PreverifyHash|PreverifySig || !pm.HashOK || !pm.SigOK {
		t.Fatalf("fixture preverify: mask=%b HashOK=%v SigOK=%v, want both evaluated and OK", pm.ValidMask, pm.HashOK, pm.SigOK)
	}
	if err := VerifyMomentumStaticWithPreverified(m, pm); err != nil {
		t.Fatalf("unmodified preverified momentum rejected: %v", err)
	}
	return pm
}

// assertCachedVerdict checks the cached verdict for m against want and against
// uncached VerifyMomentumStatic, which must always agree.
func assertCachedVerdict(t *testing.T, m *nom.Momentum, pm *PreverifiedMomentum, want error) {
	t.Helper()
	got := VerifyMomentumStaticWithPreverified(m, pm)
	if want == nil {
		if got != nil {
			t.Fatalf("cached verify: got %v, want nil", got)
		}
	} else if !errors.Is(got, want) {
		t.Fatalf("cached verify: got %v, want %v (stale Stage-2 verdict reused)", got, want)
	}
	if uncached := VerifyMomentumStatic(m); !errorsEqual(got, uncached) {
		t.Fatalf("cached/uncached parity: cached=%v uncached=%v", got, uncached)
	}
}

// preverifyMutationCase is one in-place mutation of a preverifyFixtureMomentum
// that leaves m.Hash untouched, with the uncached verdict it produces on v1 and
// v2 momentums.
type preverifyMutationCase struct {
	name   string
	mutate func(m *nom.Momentum)
	wantV1 error
	wantV2 error
}

func (tc preverifyMutationCase) want(version uint64) error {
	if version >= 2 {
		return tc.wantV2
	}
	return tc.wantV1
}

// preverifyMutationCases covers every ComputeHash preimage field (including
// Data/Content element, length and order changes), PublicKey and Signature.
func preverifyMutationCases() []preverifyMutationCase {
	extraHeader := types.AccountHeader{
		Address:    types.Address{0x03},
		HashHeight: types.HashHeight{Hash: types.Hash{0x33}, Height: 1},
	}
	return []preverifyMutationCase{
		{"Version", func(m *nom.Momentum) { m.Version++ }, vmerr.ErrMHashInvalid, vmerr.ErrMHashInvalid},
		{"ChainIdentifier", func(m *nom.Momentum) { m.ChainIdentifier++ }, vmerr.ErrMHashInvalid, vmerr.ErrMHashInvalid},
		{"PreviousHash", func(m *nom.Momentum) { m.PreviousHash[0] ^= 1 }, vmerr.ErrMHashInvalid, vmerr.ErrMHashInvalid},
		{"Height", func(m *nom.Momentum) { m.Height++ }, vmerr.ErrMHashInvalid, vmerr.ErrMHashInvalid},
		{"TimestampUnix", func(m *nom.Momentum) { m.TimestampUnix++ }, vmerr.ErrMHashInvalid, vmerr.ErrMHashInvalid},
		{"Data[0] byte flip", func(m *nom.Momentum) { m.Data[0] ^= 1 }, vmerr.ErrMHashInvalid, vmerr.ErrMHashInvalid},
		{"Data append", func(m *nom.Momentum) { m.Data = append(m.Data, 0) }, vmerr.ErrMHashInvalid, vmerr.ErrMHashInvalid},
		{"Data cleared", func(m *nom.Momentum) { m.Data = nil }, vmerr.ErrMHashInvalid, vmerr.ErrMHashInvalid},
		{"Content[0].Hash", func(m *nom.Momentum) { m.Content[0].Hash[0] ^= 1 }, vmerr.ErrMHashInvalid, vmerr.ErrMHashInvalid},
		{"Content[0].Height", func(m *nom.Momentum) { m.Content[0].Height++ }, vmerr.ErrMHashInvalid, vmerr.ErrMHashInvalid},
		{"Content[0].Address", func(m *nom.Momentum) { m.Content[0].Address[0] ^= 1 }, vmerr.ErrMHashInvalid, vmerr.ErrMHashInvalid},
		{"Content truncated", func(m *nom.Momentum) { m.Content = m.Content[:1] }, vmerr.ErrMHashInvalid, vmerr.ErrMHashInvalid},
		{"Content appended", func(m *nom.Momentum) { m.Content = append(m.Content, extraHeader) }, vmerr.ErrMHashInvalid, vmerr.ErrMHashInvalid},
		{"Content reordered", func(m *nom.Momentum) { m.Content[0], m.Content[1] = m.Content[1], m.Content[0] }, vmerr.ErrMHashInvalid, vmerr.ErrMHashInvalid},
		{"ChangesHash", func(m *nom.Momentum) { m.ChangesHash[0] ^= 1 }, vmerr.ErrMHashInvalid, vmerr.ErrMHashInvalid},
		// Next prices enter the preimage only for Version >= 2; a V1 momentum's
		// hash is unaffected, so uncached and cached verification both pass.
		{"NextFusionPrice", func(m *nom.Momentum) { m.NextFusionPrice++ }, nil, vmerr.ErrMHashInvalid},
		{"NextWorkPrice", func(m *nom.Momentum) { m.NextWorkPrice++ }, nil, vmerr.ErrMHashInvalid},
		{"PublicKey[0] byte flip", func(m *nom.Momentum) { m.PublicKey[0] ^= 1 }, vmerr.ErrMSignatureInvalid, vmerr.ErrMSignatureInvalid},
		{"Signature[0] byte flip", func(m *nom.Momentum) { m.Signature[0] ^= 1 }, vmerr.ErrMSignatureInvalid, vmerr.ErrMSignatureInvalid},
	}
}

// TestPreverifiedMomentumInPlaceMutationInvalidatesCache is the LUP-224 (#84)
// regression: mutating any ComputeHash preimage field, PublicKey or Signature
// in place after PreverifyMomentum, while leaving m.Hash untouched, must not
// reuse the stale HashOK/SigOK verdicts.
func TestPreverifiedMomentumInPlaceMutationInvalidatesCache(t *testing.T) {
	t.Parallel()

	for _, version := range []uint64{1, 2} {
		for _, tc := range preverifyMutationCases() {
			want := tc.want(version)
			t.Run(fmt.Sprintf("v%d/%s", version, tc.name), func(t *testing.T) {
				m := preverifyFixtureMomentum(version)
				pm := mustPreverifyValid(t, m)
				hashBefore := m.Hash

				tc.mutate(m)
				if m.Hash != hashBefore {
					t.Fatalf("mutation must leave m.Hash untouched")
				}
				assertCachedVerdict(t, m, pm, want)
			})
		}
	}
}

// TestPreverifiedMomentumRestoredFieldDropsStaleRejection is the reverse of
// the LUP-224 regression: PreverifyMomentum runs on a mutated momentum, so a
// false HashOK (or SigOK) verdict is cached; restoring the original field
// values in place makes m valid again under the same pointer and Hash, and
// the stale rejection must not be reused.
func TestPreverifiedMomentumRestoredFieldDropsStaleRejection(t *testing.T) {
	t.Parallel()

	for _, version := range []uint64{1, 2} {
		for _, tc := range preverifyMutationCases() {
			want := tc.want(version)
			if want == nil {
				continue // the mutation leaves m valid, so no rejection is cached
			}
			t.Run(fmt.Sprintf("v%d/%s", version, tc.name), func(t *testing.T) {
				m := preverifyFixtureMomentum(version)
				orig := m.Copy()
				tc.mutate(m)
				if m.Hash != orig.Hash {
					t.Fatalf("mutation must leave m.Hash untouched")
				}

				pm := PreverifyMomentum(m)
				switch {
				case errors.Is(want, vmerr.ErrMHashInvalid):
					if pm.ValidMask&PreverifyHash == 0 || pm.HashOK {
						t.Fatalf("preverify of mutated momentum: mask=%b HashOK=%v, want hash evaluated and HashOK=false", pm.ValidMask, pm.HashOK)
					}
				case errors.Is(want, vmerr.ErrMSignatureInvalid):
					if pm.ValidMask&PreverifySig == 0 || !pm.HashOK || pm.SigOK {
						t.Fatalf("preverify of mutated momentum: mask=%b HashOK=%v SigOK=%v, want sig evaluated, HashOK=true and SigOK=false", pm.ValidMask, pm.HashOK, pm.SigOK)
					}
				default:
					t.Fatalf("unexpected case verdict %v", want)
				}
				// The stale rejection is correct while m is still mutated.
				assertCachedVerdict(t, m, pm, want)

				*m = *orig // restore every field in place; the pointer is unchanged
				if pm.Momentum != m || pm.MomentumHash != m.Hash {
					t.Fatalf("restored momentum must keep the preverified pointer and Hash")
				}
				assertCachedVerdict(t, m, pm, nil)
			})
		}
	}
}

// TestPreverifiedMomentumFastPathStillConsulted proves the snapshot comparison
// keeps the Stage-2 cache live for unmodified momentums (including after a
// mutation is reverted), and that a hand-built PreverifiedMomentum without
// PreverifyMomentum snapshots never short-circuits the hash check.
func TestPreverifiedMomentumFastPathStillConsulted(t *testing.T) {
	t.Parallel()

	for _, version := range []uint64{1, 2} {
		m := preverifyFixtureMomentum(version)
		pm := mustPreverifyValid(t, m)

		// Forcing the cached verdicts false must surface through the fast path,
		// which only happens if matchesHash/matchesSig still hit.
		pm.HashOK = false
		if err := VerifyMomentumStaticWithPreverified(m, pm); !errors.Is(err, vmerr.ErrMHashInvalid) {
			t.Fatalf("v%d: forced HashOK=false on unmodified momentum: got %v, want ErrMHashInvalid (cache bypassed)", version, err)
		}
		pm.HashOK = true
		pm.SigOK = false
		if err := VerifyMomentumStaticWithPreverified(m, pm); !errors.Is(err, vmerr.ErrMSignatureInvalid) {
			t.Fatalf("v%d: forced SigOK=false on unmodified momentum: got %v, want ErrMSignatureInvalid (cache bypassed)", version, err)
		}
		pm.SigOK = true

		// Mutating then restoring every preimage field returns to a cache hit.
		m.Data[0] ^= 1
		m.Content[0].Height++
		m.NextWorkPrice++
		m.Data[0] ^= 1
		m.Content[0].Height--
		m.NextWorkPrice--
		pm.HashOK = false
		if err := VerifyMomentumStaticWithPreverified(m, pm); !errors.Is(err, vmerr.ErrMHashInvalid) {
			t.Fatalf("v%d: reverted mutation must hit the cache again: got %v, want ErrMHashInvalid", version, err)
		}
	}

	// Hand-built verdict claiming HashOK for a momentum whose Hash is wrong.
	m := preverifyFixtureMomentum(2)
	m.Height++
	forged := &PreverifiedMomentum{
		Momentum:     m,
		MomentumHash: m.Hash,
		ValidMask:    PreverifyHash,
		HashOK:       true,
	}
	if err := VerifyMomentumStaticWithPreverified(m, forged); !errors.Is(err, vmerr.ErrMHashInvalid) {
		t.Fatalf("hand-built PreverifiedMomentum without snapshot: got %v, want ErrMHashInvalid", err)
	}
}

// mutateFirstLeaf flips the first settable scalar reachable from v (descending
// into element 0 of arrays/slices and the first mutable struct field), in place.
func mutateFirstLeaf(v reflect.Value) bool {
	switch v.Kind() {
	case reflect.Uint, reflect.Uint8, reflect.Uint16, reflect.Uint32, reflect.Uint64:
		v.SetUint(v.Uint() ^ 1)
		return true
	case reflect.Int, reflect.Int8, reflect.Int16, reflect.Int32, reflect.Int64:
		v.SetInt(v.Int() ^ 1)
		return true
	case reflect.Bool:
		v.SetBool(!v.Bool())
		return true
	case reflect.Array, reflect.Slice:
		return v.Len() > 0 && mutateFirstLeaf(v.Index(0))
	case reflect.Struct:
		for i := range v.NumField() {
			if f := v.Field(i); f.CanSet() && mutateFirstLeaf(f) {
				return true
			}
		}
	}
	return false
}

// TestPreverifiedMomentumSnapshotCoversComputeHashPreimage guards the snapshot
// against drift from nom.Momentum.ComputeHash: every field of nom.Momentum is
// mutated in place after PreverifyMomentum; fields that change ComputeHash must
// be exactly the documented preimage set and must all yield ErrMHashInvalid,
// and every mutation must keep cached/uncached parity. A field later added to
// ComputeHash but not to snapshotHashPreimage fails this test.
func TestPreverifiedMomentumSnapshotCoversComputeHashPreimage(t *testing.T) {
	t.Parallel()

	v1Preimage := []string{"Version", "ChainIdentifier", "PreviousHash", "Height", "TimestampUnix", "Data", "Content", "ChangesHash"}
	wantPreimage := map[uint64][]string{
		1: v1Preimage,
		2: append(slices.Clone(v1Preimage), "NextFusionPrice", "NextWorkPrice"),
	}

	typ := reflect.TypeFor[nom.Momentum]()
	for _, version := range []uint64{1, 2} {
		var gotPreimage []string
		for i := range typ.NumField() {
			name := typ.Field(i).Name
			m := preverifyFixtureMomentum(version)
			pm := mustPreverifyValid(t, m)
			before := m.ComputeHash()

			if !mutateFirstLeaf(reflect.ValueOf(m).Elem().Field(i)) {
				t.Fatalf("v%d: cannot mutate nom.Momentum.%s in place; extend the fixture or mutateFirstLeaf", version, name)
			}
			got := VerifyMomentumStaticWithPreverified(m, pm)
			if uncached := VerifyMomentumStatic(m); !errorsEqual(got, uncached) {
				t.Fatalf("v%d %s: cached/uncached parity: cached=%v uncached=%v", version, name, got, uncached)
			}
			if m.ComputeHash() != before {
				gotPreimage = append(gotPreimage, name)
				if !errors.Is(got, vmerr.ErrMHashInvalid) {
					t.Fatalf("v%d %s: preimage field mutated in place: got %v, want ErrMHashInvalid", version, name, got)
				}
			}
		}
		if !slices.Equal(gotPreimage, wantPreimage[version]) {
			t.Fatalf("v%d ComputeHash preimage fields = %v, want %v (update snapshotHashPreimage/hashPreimageEqual)", version, gotPreimage, wantPreimage[version])
		}
	}
}

// newPreverifyTxFixture returns a harness and a valid, signed height-2
// MomentumTransaction extending its genesis.
func newPreverifyTxFixture(t *testing.T) (*testHarness, *nom.Momentum, *chain.MomentumTransaction) {
	t.Helper()
	h := newHarness(t, nil)
	m1, _ := h.mp.Frontier()

	m2 := &nom.Momentum{
		Version:         1,
		ChainIdentifier: 1,
		PreviousHash:    m1.Hash,
		Height:          2,
		TimestampUnix:   1_700_000_010,
		ChangesHash:     storage.NewPatch().PatchHash(),
	}
	signMomentum(m2, h.producer)
	tx := &chain.MomentumTransaction{
		Detailed: &nom.DetailedMomentum{Momentum: m2},
		Changes:  storage.NewPatch(),
	}
	return h, m2, tx
}

// TestVerifyMomentumTransactionPreverifiedInPlaceMutation exercises the
// production wiring (Context.WithPreverifiedMomentum -> VerifyMomentumTransaction):
// a hashed field mutated in place after Stage-2 must fail with ErrMHashInvalid.
func TestVerifyMomentumTransactionPreverifiedInPlaceMutation(t *testing.T) {
	t.Parallel()
	h, m2, tx := newPreverifyTxFixture(t)
	pm := PreverifyMomentum(m2)
	vctx := h.ctx().WithPreverifiedMomentum(pm)

	if err := VerifyMomentumTransaction(vctx, tx, stubSealVerifier{}); err != nil {
		t.Fatalf("unmodified preverified MomentumTransaction failed: %v", err)
	}
	// Control: the context-attached verdicts are consulted for the untouched
	// momentum, so forcing them false must surface through
	// VerifyMomentumTransaction.
	pm.HashOK = false
	if err := VerifyMomentumTransaction(vctx, tx, stubSealVerifier{}); !errors.Is(err, vmerr.ErrMHashInvalid) {
		t.Fatalf("forced HashOK=false on unmodified momentum: got %v, want ErrMHashInvalid (context cache not consulted)", err)
	}
	pm.HashOK = true
	pm.SigOK = false
	if err := VerifyMomentumTransaction(vctx, tx, stubSealVerifier{}); !errors.Is(err, vmerr.ErrMSignatureInvalid) {
		t.Fatalf("forced SigOK=false on unmodified momentum: got %v, want ErrMSignatureInvalid (context cache not consulted)", err)
	}
	pm.SigOK = true

	m2.TimestampUnix++
	if err := VerifyMomentumTransaction(vctx, tx, stubSealVerifier{}); !errors.Is(err, vmerr.ErrMHashInvalid) {
		t.Fatalf("in-place TimestampUnix mutation after PreverifyMomentum: got %v, want ErrMHashInvalid", err)
	}
}

// TestVerifyMomentumTransactionPreverifiedRestoredFieldDropsStaleRejection is
// the reverse of TestVerifyMomentumTransactionPreverifiedInPlaceMutation
// through the Context wiring: Stage-2 runs on a mutated momentum and caches a
// rejection, the field is restored in place, and VerifyMomentumTransaction
// must accept the now-valid momentum instead of reusing the stale verdict.
func TestVerifyMomentumTransactionPreverifiedRestoredFieldDropsStaleRejection(t *testing.T) {
	t.Parallel()

	// Each toggle is its own inverse: applied once it invalidates m, applied
	// again it restores the original value.
	cases := []struct {
		name   string
		toggle func(m *nom.Momentum)
		want   error
	}{
		{"TimestampUnix", func(m *nom.Momentum) { m.TimestampUnix ^= 1 }, vmerr.ErrMHashInvalid},
		{"Signature[0]", func(m *nom.Momentum) { m.Signature[0] ^= 1 }, vmerr.ErrMSignatureInvalid},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			h, m2, tx := newPreverifyTxFixture(t)

			tc.toggle(m2)
			pm := PreverifyMomentum(m2)
			wantHashOK := !errors.Is(tc.want, vmerr.ErrMHashInvalid)
			if pm.ValidMask&(PreverifyHash|PreverifySig) != PreverifyHash|PreverifySig ||
				pm.HashOK != wantHashOK || (wantHashOK && pm.SigOK) {
				t.Fatalf("preverify of mutated momentum: mask=%b HashOK=%v SigOK=%v, want both evaluated and a cached %v", pm.ValidMask, pm.HashOK, pm.SigOK, tc.want)
			}
			vctx := h.ctx().WithPreverifiedMomentum(pm)
			if err := VerifyMomentumTransaction(vctx, tx, stubSealVerifier{}); !errors.Is(err, tc.want) {
				t.Fatalf("mutated momentum: got %v, want %v", err, tc.want)
			}

			tc.toggle(m2)
			if err := VerifyMomentumTransaction(vctx, tx, stubSealVerifier{}); err != nil {
				t.Fatalf("restored momentum, transaction verifier: got %v, want nil (stale Stage-2 rejection reused)", err)
			}
			if err := VerifyMomentumStaticWithPreverified(m2, pm); err != nil {
				t.Fatalf("restored momentum, static verifier: got %v, want nil (stale Stage-2 rejection reused)", err)
			}
		})
	}
}
