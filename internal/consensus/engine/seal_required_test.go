package engine

import (
	"errors"
	"testing"

	"github.com/zenon-network/go-zenon-v1/internal/chain"
	"github.com/zenon-network/go-zenon-v1/internal/nom"
)

// LUP-188 / #51 helpers: every nil-able SealVerifier representation must be
// treated as absent so seal-requiring constructors fail closed.

type ptrSeal struct{}

func (*ptrSeal) VerifySeal(*chain.MomentumStore, *nom.Momentum) error { return nil }
func (*ptrSeal) MaxReorgDepth(uint64, uint64) uint64                  { return 0 }

type valueSeal struct{}

func (valueSeal) VerifySeal(*chain.MomentumStore, *nom.Momentum) error { return nil }
func (valueSeal) MaxReorgDepth(uint64, uint64) uint64                  { return 0 }

type funcSeal func() error

func (f funcSeal) VerifySeal(*chain.MomentumStore, *nom.Momentum) error { return f() }
func (funcSeal) MaxReorgDepth(uint64, uint64) uint64                    { return 0 }

type mapSeal map[string]struct{}

func (mapSeal) VerifySeal(*chain.MomentumStore, *nom.Momentum) error { return nil }
func (mapSeal) MaxReorgDepth(uint64, uint64) uint64                  { return 0 }

func TestIsNilSealVerifier(t *testing.T) {
	var typedNilPtr *ptrSeal
	var typedNilFunc funcSeal
	var typedNilMap mapSeal
	var typedNilSwitcher *ConsensusSwitcher
	cases := []struct {
		name string
		v    SealVerifier
		want bool
	}{
		{"untyped nil", nil, true},
		{"typed-nil pointer", typedNilPtr, true},
		{"typed-nil *ConsensusSwitcher", typedNilSwitcher, true},
		{"typed-nil func", typedNilFunc, true},
		{"typed-nil map", typedNilMap, true},
		{"pointer", &ptrSeal{}, false},
		{"value struct", valueSeal{}, false},
		{"func", funcSeal(func() error { return nil }), false},
		{"empty non-nil map", mapSeal{}, false},
	}
	for _, tc := range cases {
		if got := IsNilSealVerifier(tc.v); got != tc.want {
			t.Errorf("%s: IsNilSealVerifier = %v, want %v", tc.name, got, tc.want)
		}
	}
}

func TestRequireSealVerifier(t *testing.T) {
	var typedNil *ptrSeal
	var typedNilFunc funcSeal
	var typedNilMap mapSeal
	var typedNilSwitcher *ConsensusSwitcher
	usable := &ptrSeal{}

	for _, tc := range []struct {
		name string
		v    SealVerifier
	}{
		{"nil", nil},
		{"typed-nil pointer", typedNil},
		{"typed-nil func", typedNilFunc},
		{"typed-nil map", typedNilMap},
		{"typed-nil *ConsensusSwitcher", typedNilSwitcher},
	} {
		if got, err := RequireSealVerifier(tc.v); !errors.Is(err, ErrSealVerifierRequired) || got != nil {
			t.Fatalf("%s: got (%v, %v), want (nil, ErrSealVerifierRequired)", tc.name, got, err)
		}
	}
	if got, err := RequireSealVerifier(usable); err != nil || got != SealVerifier(usable) {
		t.Fatalf("usable pointer: got (%v, %v), want (%v, nil)", got, err, usable)
	}
	if got, err := RequireSealVerifier(valueSeal{}); err != nil || got != SealVerifier(valueSeal{}) {
		t.Fatalf("usable value: got (%v, %v), want (valueSeal{}, nil)", got, err)
	}
}

// statePtrSeal is a non-zero-size pointer stub: distinct allocations are
// guaranteed distinct addresses (zero-size ones such as *ptrSeal may share one).
type statePtrSeal struct{ depth uint64 }

func (*statePtrSeal) VerifySeal(*chain.MomentumStore, *nom.Momentum) error { return nil }
func (s *statePtrSeal) MaxReorgDepth(uint64, uint64) uint64                { return s.depth }

type fieldSeal struct{ n int }

func (fieldSeal) VerifySeal(*chain.MomentumStore, *nom.Momentum) error { return nil }
func (fieldSeal) MaxReorgDepth(uint64, uint64) uint64                  { return 0 }

type sliceSeal []int

func (sliceSeal) VerifySeal(*chain.MomentumStore, *nom.Momentum) error { return nil }
func (sliceSeal) MaxReorgDepth(uint64, uint64) uint64                  { return 0 }

// funcFieldSeal's TYPE is not comparable: `==` on it is a run-time panic.
type funcFieldSeal struct{ f func() }

func (funcFieldSeal) VerifySeal(*chain.MomentumStore, *nom.Momentum) error { return nil }
func (funcFieldSeal) MaxReorgDepth(uint64, uint64) uint64                  { return 0 }

// anyFieldSeal's TYPE is comparable, but `==` still panics at run time when the
// field holds an uncomparable dynamic value such as a map.
type anyFieldSeal struct{ x any }

func (anyFieldSeal) VerifySeal(*chain.MomentumStore, *nom.Momentum) error { return nil }
func (anyFieldSeal) MaxReorgDepth(uint64, uint64) uint64                  { return 0 }

// TestSameSealVerifier covers every SealVerifier representation a Pipeline and
// ReorgManager might be wired with: two components agree only when they
// provably hold the same verifier, and the comparison never panics, even for
// uncomparable dynamic types (funcs, maps, slices, structs holding them).
func TestSameSealVerifier(t *testing.T) {
	var typedNilPtr *ptrSeal
	var typedNilFunc funcSeal
	var typedNilMap mapSeal
	var typedNilSwitcher *ConsensusSwitcher
	sw1, sw2 := &ConsensusSwitcher{}, &ConsensusSwitcher{}
	p1, p2 := &statePtrSeal{depth: 7}, &statePtrSeal{depth: 7}
	fn := funcSeal(func() error { return nil })
	fnOther := funcSeal(func() error { return ErrMProducerInvalid })
	m1, m2 := mapSeal{"a": {}}, mapSeal{"a": {}}
	backing := []int{1, 2, 3}
	s1 := sliceSeal(backing)
	uncomparableField := funcFieldSeal{f: func() {}}
	mapInAny := anyFieldSeal{x: map[int]int{1: 1}}

	cases := []struct {
		name string
		a, b SealVerifier
		want bool
	}{
		{"untyped nil, untyped nil", nil, nil, true},
		{"untyped nil, typed-nil pointer", nil, typedNilPtr, true},
		{"typed-nil pointer, typed-nil func", typedNilPtr, typedNilFunc, true},
		{"typed-nil map, typed-nil *ConsensusSwitcher", typedNilMap, typedNilSwitcher, true},
		{"nil, *ConsensusSwitcher", nil, sw1, false},
		{"typed-nil *ConsensusSwitcher, *ConsensusSwitcher", typedNilSwitcher, sw1, false},
		{"nil, func", nil, fn, false},
		{"nil, map", nil, m1, false},
		{"same *ConsensusSwitcher", sw1, sw1, true},
		{"distinct *ConsensusSwitcher", sw1, sw2, false},
		{"same pointer stub", p1, p1, true},
		{"distinct pointer stubs", p1, p2, false},
		{"pointer stub vs *ConsensusSwitcher", p1, sw1, false},
		{"equal empty struct stubs", valueSeal{}, valueSeal{}, true},
		{"equal struct stubs", fieldSeal{n: 1}, fieldSeal{n: 1}, true},
		{"different struct stubs", fieldSeal{n: 1}, fieldSeal{n: 2}, false},
		{"struct stub vs pointer stub", valueSeal{}, p1, false},
		// Funcs can never be proven identical (see SameSealVerifier): fail closed.
		{"same func stub", fn, fn, false},
		{"different func stubs", fn, fnOther, false},
		{"same map", m1, m1, true},
		{"distinct maps with equal contents", m1, m2, false},
		{"same slice", s1, s1, true},
		{"same backing array, different length", s1, s1[:2], false},
		{"distinct slices with equal contents", s1, sliceSeal([]int{1, 2, 3}), false},
		{"uncomparable struct type, same value", uncomparableField, uncomparableField, false},
		{"comparable struct type holding a map, same value", mapInAny, mapInAny, false},
		{"comparable struct type holding a map vs an int", mapInAny, anyFieldSeal{x: 1}, false},
		{"comparable struct type holding equal ints", anyFieldSeal{x: 1}, anyFieldSeal{x: 1}, true},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			for _, dir := range []struct {
				label string
				a, b  SealVerifier
			}{{"a,b", tc.a, tc.b}, {"b,a", tc.b, tc.a}} {
				got, panicked := sameSealVerifierNoPanic(dir.a, dir.b)
				if panicked != nil {
					t.Fatalf("SameSealVerifier(%s) panicked: %v", dir.label, panicked)
				}
				if got != tc.want {
					t.Fatalf("SameSealVerifier(%s) = %v, want %v", dir.label, got, tc.want)
				}
			}
		})
	}
}

func sameSealVerifierNoPanic(a, b SealVerifier) (same bool, panicked any) {
	defer func() { panicked = recover() }()
	return SameSealVerifier(a, b), nil
}
