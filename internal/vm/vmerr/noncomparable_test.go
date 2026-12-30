package vmerr

import (
	"errors"
	"fmt"
	"io"
	"reflect"
	"strings"
	"testing"
)

// Issue #75 / LUP-226: IsValidationError must never panic, whatever the
// dynamic type of err. Indexing a map[error]T with an interface value whose
// dynamic type is not hashable panics with "hash of unhashable type". The
// fixtures below cover every shape of such a value, including the trap where
// reflect reports the outer type as comparable but hashing still panics
// because an interface field holds a non-comparable value.

// sliceErr is a value-type error whose kind (slice) is not comparable.
type sliceErr []error

func (e sliceErr) Error() string {
	parts := make([]string, 0, len(e))
	for _, err := range e {
		if err == nil {
			parts = append(parts, "<nil>")
			continue
		}
		parts = append(parts, err.Error())
	}
	return "slice error [" + strings.Join(parts, "; ") + "]"
}

func (e sliceErr) Unwrap() []error { return []error(e) }

// structSliceErr is a value-type struct error that is not comparable because
// it has a slice field.
type structSliceErr struct {
	errs []error
}

func (e structSliceErr) Error() string { return "struct slice error: " + sliceErr(e.errs).Error() }

func (e structSliceErr) Unwrap() []error { return e.errs }

// ifaceFieldErr is the Comparable()==true trap: reflect reports the struct as
// comparable because its only field is an interface, but hashing it panics
// when that field's dynamic value is non-comparable (e.g. a sliceErr).
type ifaceFieldErr struct {
	inner error
}

func (e ifaceFieldErr) Error() string {
	if e.inner == nil {
		return "iface field error"
	}
	return "iface field error: " + e.inner.Error()
}

func (e ifaceFieldErr) Unwrap() error { return e.inner }

// unwrapOneErr is a non-comparable value-type error with a single-error
// Unwrap() error method.
type unwrapOneErr struct {
	cause error
	tags  []string
}

func (e unwrapOneErr) Error() string {
	cause := "<nil>"
	if e.cause != nil {
		cause = e.cause.Error()
	}
	return fmt.Sprintf("unwrap-one error %v: %s", e.tags, cause)
}

func (e unwrapOneErr) Unwrap() error { return e.cause }

// funcErr is a value-type error whose kind (func) is not comparable.
type funcErr func() error

func (f funcErr) Error() string { return "func error" }

func (f funcErr) Unwrap() error { return f() }

// mapErr is a value-type error whose kind (map) is not comparable.
type mapErr map[string]error

func (m mapErr) Error() string { return fmt.Sprintf("map error (%d entries)", len(m)) }

func (m mapErr) Unwrap() []error {
	out := make([]error, 0, len(m))
	for _, err := range m {
		out = append(out, err)
	}
	return out
}

// isOnlyErr is a non-comparable, slice-backed error with no Unwrap method. It
// matches errors.Is targets solely through its custom Is method, so errors.Is
// never descends into its elements: an element matches only if it is the
// target itself. Every classification target is a pointer, so the element ==
// target comparison cannot panic.
type isOnlyErr []error

func (e isOnlyErr) Error() string { return "is-only " + sliceErr(e).Error() }

func (e isOnlyErr) Is(target error) bool {
	for _, m := range e {
		if m == target {
			return true
		}
	}
	return false
}

// hashPanics reports whether using err as a map[error] key panics.
func hashPanics(err error) (panicked bool) {
	defer func() { panicked = recover() != nil }()
	m := map[error]struct{}{io.EOF: {}}
	_, _ = m[err]
	return false
}

// isValidationErrorNoPanic calls IsValidationError and converts a panic into a
// test failure, so one regression reports every failing case instead of
// aborting the test binary.
func isValidationErrorNoPanic(t *testing.T, err error) (got bool) {
	t.Helper()
	defer func() {
		if r := recover(); r != nil {
			t.Fatalf("IsValidationError(%T) panicked: %v", err, r)
		}
	}()
	return IsValidationError(err)
}

// TestNonComparableFixturesAreUnhashable pins the premise of the regression:
// every non-comparable fixture really panics when used as a map key, and the
// ifaceFieldErr trap really reports Comparable()==true.
func TestNonComparableFixturesAreUnhashable(t *testing.T) {
	t.Parallel()

	unhashable := []error{
		sliceErr{io.EOF},
		sliceErr{},
		structSliceErr{errs: []error{io.EOF}},
		ifaceFieldErr{inner: sliceErr{io.EOF}},
		ifaceFieldErr{inner: ifaceFieldErr{inner: sliceErr{ErrABHashInvalid}}},
		unwrapOneErr{cause: ErrABHashInvalid},
		funcErr(func() error { return nil }),
		mapErr{"k": io.EOF},
		isOnlyErr{ErrABHashInvalid},
	}
	for _, err := range unhashable {
		if !hashPanics(err) {
			t.Fatalf("fixture %T (%v) unexpectedly hashable; test would not exercise LUP-226", err, err)
		}
	}

	// The trap: reflect says comparable, hashing still panics.
	trap := ifaceFieldErr{inner: sliceErr{ErrABHashInvalid}}
	if !reflect.TypeOf(trap).Comparable() {
		t.Fatalf("ifaceFieldErr must report Comparable()==true to cover the reflect trap")
	}
	if !hashPanics(trap) {
		t.Fatalf("ifaceFieldErr{sliceErr} must panic when hashed")
	}

	// Controls: hashable values do not panic.
	for _, err := range []error{ErrABHashInvalid, io.EOF, ifaceFieldErr{inner: ErrABHashInvalid}, UncommittedBodyError(sliceErr{io.EOF})} {
		if hashPanics(err) {
			t.Fatalf("control %T unexpectedly panicked when hashed", err)
		}
	}
}

func TestIsValidationErrorNonComparableErrorsLUP226(t *testing.T) {
	t.Parallel()

	dbErr := errors.New("pebble I/O fault")

	cases := []struct {
		name string
		err  error
		want bool
	}{
		// Baseline shapes.
		{"nil", nil, false},
		{"direct AB verdict", ErrABHashInvalid, true},
		{"direct M verdict", ErrMSignatureInvalid, true},
		{"direct aliased pow verdict", ErrMBlockPriceTooSmall, true},
		{"plain non-verdict", io.EOF, false},
		{"non-verdict VM sentinel", ErrInsufficientBalance, false},
		{"wrapped verdict", fmt.Errorf("verify: %w", ErrABPoWInvalid), true},
		{"double-wrapped verdict", fmt.Errorf("outer: %w", fmt.Errorf("inner: %w", ErrMHashInvalid)), true},
		{"wrapped non-verdict", fmt.Errorf("db: %w", io.EOF), false},

		// errors.Join.
		{"join with verdict", errors.Join(io.EOF, ErrABHashInvalid), true},
		{"join without verdict", errors.Join(io.EOF, dbErr), false},
		{"join of non-comparable with verdict", errors.Join(sliceErr{io.EOF}, ErrMHashInvalid), true},
		{"join of non-comparable only", errors.Join(sliceErr{io.EOF}, structSliceErr{errs: []error{dbErr}}), false},
		{"join of non-comparable hiding verdict", errors.Join(io.EOF, sliceErr{ErrABMAStale}), true},

		// *uncommittedBodyErr (the second, u.cause map lookup).
		{"body wraps verdict", UncommittedBodyError(ErrABSignatureInvalid), true},
		{"body wraps non-verdict", UncommittedBodyError(dbErr), false},
		{"body wraps non-comparable non-verdict", UncommittedBodyError(sliceErr{io.EOF}), false},
		{"body wraps non-comparable verdict", UncommittedBodyError(sliceErr{ErrABPoWInvalid}), true},
		{"body wraps struct-slice non-verdict", UncommittedBodyError(structSliceErr{errs: []error{io.EOF}}), false},
		{"body wraps iface-field trap verdict", UncommittedBodyError(ifaceFieldErr{inner: sliceErr{ErrMProducerInvalid}}), true},
		{"body wraps unwrap-one verdict", UncommittedBodyError(unwrapOneErr{cause: ErrMChangesHashInvalid}), true},
		{"wrapped body wraps non-comparable", fmt.Errorf("x: %w", UncommittedBodyError(sliceErr{io.EOF})), false},

		// Value-type sliceErr.
		{"empty sliceErr", sliceErr{}, false},
		{"nil-element sliceErr", sliceErr{nil}, false},
		{"sliceErr non-verdict", sliceErr{io.EOF, dbErr}, false},
		{"sliceErr verdict", sliceErr{io.EOF, ErrABHashInvalid}, true},
		{"wrapped sliceErr verdict", fmt.Errorf("w: %w", sliceErr{ErrABHashInvalid}), true},

		// Value-type struct{ errs []error }.
		{"structSliceErr nil slice", structSliceErr{}, false},
		{"structSliceErr non-verdict", structSliceErr{errs: []error{io.EOF}}, false},
		{"structSliceErr verdict", structSliceErr{errs: []error{ErrMProducerInvalid}}, true},

		// Value-type struct{ inner error } holding a sliceErr (Comparable()==true trap).
		{"iface-field trap non-verdict", ifaceFieldErr{inner: sliceErr{io.EOF}}, false},
		{"iface-field trap verdict", ifaceFieldErr{inner: sliceErr{ErrABMAStale}}, true},
		{"nested iface-field trap verdict", ifaceFieldErr{inner: ifaceFieldErr{inner: sliceErr{ErrMMissing}}}, true},
		{"iface-field hashable verdict", ifaceFieldErr{inner: ErrABHashInvalid}, true},
		{"iface-field nil inner", ifaceFieldErr{}, false},

		// Custom non-comparable error whose Unwrap() error returns a verdict.
		{"unwrap-one verdict", unwrapOneErr{cause: ErrABSignatureMissing, tags: []string{"peer"}}, true},
		{"unwrap-one non-verdict", unwrapOneErr{cause: io.EOF, tags: []string{"peer"}}, false},
		{"unwrap-one nil cause", unwrapOneErr{}, false},

		// Custom Is(error) bool on a non-comparable value with no Unwrap method.
		{"is-only verdict", isOnlyErr{ErrABHashInvalid}, true},
		{"is-only verdict + internal", isOnlyErr{ErrABHashInvalid, ErrVerifierInternal}, false},
		{"is-only internal + verdict", isOnlyErr{ErrVerifierInternal, ErrABHashInvalid}, false},
		{"is-only non-verdict", isOnlyErr{io.EOF}, false},
		{"is-only empty", isOnlyErr{}, false},
		{"is-only does not unwrap its elements", isOnlyErr{fmt.Errorf("w: %w", ErrABHashInvalid)}, false},
		{"is-only auto-receive hash sentinel", isOnlyErr{ErrAutoReceiveHashMismatch}, true},
		{"wrapped is-only verdict", fmt.Errorf("w: %w", isOnlyErr{ErrMHashInvalid}), true},
		{"join with is-only verdict", errors.Join(io.EOF, isOnlyErr{ErrMSignatureInvalid}), true},
		{"body wraps is-only verdict", UncommittedBodyError(isOnlyErr{ErrABPoWInvalid}), true},
		{"body wraps is-only verdict + internal", UncommittedBodyError(isOnlyErr{ErrABPoWInvalid, ErrVerifierInternal}), false},

		// Other non-comparable kinds.
		{"funcErr verdict", funcErr(func() error { return ErrABSequencerNotNext }), true},
		{"funcErr nil", funcErr(func() error { return nil }), false},
		{"mapErr verdict", mapErr{"a": ErrMTimestampNotIncreasing}, true},
		{"mapErr non-verdict", mapErr{"a": io.EOF}, false},

		// Exclusions still dominate through non-comparable wrappers.
		{"sliceErr verdict + internal", sliceErr{ErrABHashInvalid, ErrVerifierInternal}, false},
		{"sliceErr of InternalError", sliceErr{InternalError(io.EOF)}, false},
		{"InternalError of sliceErr verdict", InternalError(sliceErr{ErrABHashInvalid}), false},
		{"unwrap-one failed-generation mismatch",
			unwrapOneErr{cause: NewAutoReceiveFailedGenerationMismatchError(ErrAutoReceiveHashMismatch, sliceErr{io.EOF})}, false},
		{"sliceErr failed-generation + verdict",
			sliceErr{ErrABHashInvalid, NewAutoReceiveFailedGenerationMismatchError(ErrAutoReceiveHashMismatch, dbErr)}, false},

		// Positive wrappers through non-comparable values.
		{"sliceErr auto-receive mismatch", sliceErr{NewAutoReceiveMismatchError(ErrAutoReceiveChangesHashMismatch, "detail")}, true},
		{"unwrap-one auto-receive hash sentinel", unwrapOneErr{cause: ErrAutoReceiveHashMismatch}, true},
		{"descendant of sliceErr non-verdict", DescendantVerifyError(sliceErr{io.EOF}), true},
		{"descendant of internal sliceErr", DescendantVerifyError(InternalError(sliceErr{io.EOF})), false},
		{"sliceErr of descendant", sliceErr{DescendantVerifyError(dbErr)}, true},
	}

	for _, tc := range cases {
		tc := tc
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			if got := isValidationErrorNoPanic(t, tc.err); got != tc.want {
				t.Fatalf("IsValidationError(%T %v) = %v, want %v", tc.err, tc.err, got, tc.want)
			}
		})
	}
}

// TestIsValidationErrorEveryVerdictThroughNonComparableShapesLUP226 checks all
// 74 verifier verdicts survive every non-comparable wrapping shape.
func TestIsValidationErrorEveryVerdictThroughNonComparableShapesLUP226(t *testing.T) {
	t.Parallel()

	verdicts := AllVerifierVerdicts()
	if len(verdicts) != 74 {
		t.Fatalf("AllVerifierVerdicts() len = %d, want 74", len(verdicts))
	}

	shapes := []struct {
		name string
		wrap func(error) error
	}{
		{"sliceErr", func(v error) error { return sliceErr{io.EOF, v} }},
		{"structSliceErr", func(v error) error { return structSliceErr{errs: []error{v}} }},
		{"ifaceFieldErr(sliceErr)", func(v error) error { return ifaceFieldErr{inner: sliceErr{v}} }},
		{"unwrapOneErr", func(v error) error { return unwrapOneErr{cause: v, tags: []string{"t"}} }},
		{"funcErr", func(v error) error { return funcErr(func() error { return v }) }},
		{"mapErr", func(v error) error { return mapErr{"v": v} }},
		{"UncommittedBodyError(sliceErr)", func(v error) error { return UncommittedBodyError(sliceErr{v}) }},
		{"UncommittedBodyError(unwrapOneErr)", func(v error) error { return UncommittedBodyError(unwrapOneErr{cause: v}) }},
		{"Join(sliceErr)", func(v error) error { return errors.Join(io.EOF, sliceErr{v}) }},
		{"Errorf(ifaceFieldErr(sliceErr))", func(v error) error { return fmt.Errorf("w: %w", ifaceFieldErr{inner: sliceErr{v}}) }},
	}

	for _, s := range shapes {
		for _, v := range verdicts {
			if !isValidationErrorNoPanic(t, s.wrap(v)) {
				t.Fatalf("IsValidationError(%s(%q)) = false, want true", s.name, v.Error())
			}
			if isValidationErrorNoPanic(t, s.wrap(InternalError(v))) {
				t.Fatalf("IsValidationError(%s(InternalError(%q))) = true, want false", s.name, v.Error())
			}
		}
	}
}

// TestBodyAndInternalClassifiersNonComparableLUP226 checks the sibling
// classifiers used alongside IsValidationError stay panic-free and correct for
// non-comparable inputs.
func TestBodyAndInternalClassifiersNonComparableLUP226(t *testing.T) {
	t.Parallel()

	mustNotPanic := func(name string, fn func()) {
		t.Helper()
		defer func() {
			if r := recover(); r != nil {
				t.Fatalf("%s panicked: %v", name, r)
			}
		}()
		fn()
	}

	inputs := []error{
		sliceErr{io.EOF},
		structSliceErr{errs: []error{ErrABHashInvalid}},
		ifaceFieldErr{inner: sliceErr{io.EOF}},
		unwrapOneErr{cause: ErrABHashInvalid},
		funcErr(func() error { return io.EOF }),
		mapErr{"k": io.EOF},
		isOnlyErr{io.EOF},
	}
	for _, in := range inputs {
		in := in
		mustNotPanic(fmt.Sprintf("classifiers(%T)", in), func() {
			if IsBodyDeliveryError(in) {
				t.Fatalf("IsBodyDeliveryError(%T) = true, want false", in)
			}
			if IsInternalError(in) {
				t.Fatalf("IsInternalError(%T) = true, want false", in)
			}
			body := UncommittedBodyError(in)
			if !IsBodyDeliveryError(body) {
				t.Fatalf("IsBodyDeliveryError(UncommittedBodyError(%T)) = false, want true", in)
			}
			if body.Error() != in.Error() {
				t.Fatalf("UncommittedBodyError(%T).Error() = %q, want %q", in, body.Error(), in.Error())
			}
			if UncommittedBodyError(body) != body {
				t.Fatalf("UncommittedBodyError(%T) double-wrapped", in)
			}
			internal := InternalError(in)
			if !IsInternalError(internal) || IsBodyDeliveryError(UncommittedBodyError(internal)) {
				t.Fatalf("InternalError(%T) misclassified", in)
			}
		})
	}

	// Non-comparable body wrapper nested inside another non-comparable value
	// is still detected as a body-delivery error.
	nested := sliceErr{io.EOF, UncommittedBodyError(sliceErr{io.EOF})}
	mustNotPanic("nested body", func() {
		if !IsBodyDeliveryError(nested) {
			t.Fatalf("IsBodyDeliveryError(sliceErr{UncommittedBodyError(...)}) = false, want true")
		}
		// errors.As finds the existing body wrapper, so the input is returned
		// unchanged (still a sliceErr) rather than double-wrapped.
		if _, ok := UncommittedBodyError(nested).(sliceErr); !ok {
			t.Fatalf("UncommittedBodyError(sliceErr{..., body}) must return the input unchanged")
		}
	})
}

// TestClassificationTargetsArePointersLUP226 pins the invariant the
// IsValidationError comment relies on: every errors.Is target it uses has a
// pointer dynamic type. errors.Is only skips its == check for targets whose
// type is non-comparable, so a comparable value-type target holding an
// interface field (the ifaceFieldErr trap) could still panic inside errors.Is.
// A pointer target only ever == compares against the same pointer type.
func TestClassificationTargetsArePointersLUP226(t *testing.T) {
	t.Parallel()

	targets := append(AllVerifierVerdicts(),
		ErrVerifierInternal,
		ErrAutoReceiveChangesHashMismatch,
		ErrAutoReceiveHashMismatch,
	)
	for _, target := range targets {
		if k := reflect.TypeOf(target).Kind(); k != reflect.Pointer {
			t.Fatalf("classification target %q has kind %s, want pointer (LUP-226)", target.Error(), k)
		}
	}
}

// TestIsValidationErrorCustomIsNonComparableLUP226 covers a non-comparable
// error that matches only through a custom Is(error) bool method (no Unwrap),
// for all 74 verdicts: a verdict match classifies as validation, and a match
// on ErrVerifierInternal as well takes precedence (non-validation).
func TestIsValidationErrorCustomIsNonComparableLUP226(t *testing.T) {
	t.Parallel()

	var probe error = isOnlyErr{ErrABHashInvalid}
	if _, ok := probe.(interface{ Unwrap() error }); ok {
		t.Fatalf("isOnlyErr must not implement Unwrap() error")
	}
	if _, ok := probe.(interface{ Unwrap() []error }); ok {
		t.Fatalf("isOnlyErr must not implement Unwrap() []error")
	}
	if _, ok := probe.(interface{ Is(error) bool }); !ok {
		t.Fatalf("isOnlyErr must implement Is(error) bool")
	}
	if reflect.TypeOf(probe).Comparable() {
		t.Fatalf("isOnlyErr must not be comparable")
	}
	if !hashPanics(probe) {
		t.Fatalf("isOnlyErr must panic when hashed")
	}

	verdicts := AllVerifierVerdicts()
	if len(verdicts) != 74 {
		t.Fatalf("AllVerifierVerdicts() len = %d, want 74", len(verdicts))
	}
	for _, v := range verdicts {
		if !isValidationErrorNoPanic(t, isOnlyErr{v}) {
			t.Fatalf("IsValidationError(isOnlyErr{%q}) = false, want true", v.Error())
		}
		if !isValidationErrorNoPanic(t, isOnlyErr{io.EOF, v}) {
			t.Fatalf("IsValidationError(isOnlyErr{EOF, %q}) = false, want true", v.Error())
		}
		if isValidationErrorNoPanic(t, isOnlyErr{v, ErrVerifierInternal}) {
			t.Fatalf("IsValidationError(isOnlyErr{%q, ErrVerifierInternal}) = true, want false", v.Error())
		}
		if isValidationErrorNoPanic(t, isOnlyErr{ErrVerifierInternal, v}) {
			t.Fatalf("IsValidationError(isOnlyErr{ErrVerifierInternal, %q}) = true, want false", v.Error())
		}
	}
}

// TestAutoReceiveErrorNilReceiversLUP226 covers the nil-receiver guards on the
// two exported auto-receive error types: a typed nil of either type, bare or
// wrapped, must not panic in Error, Unwrap, or the classifiers, and is
// classified by its type.
func TestAutoReceiveErrorNilReceiversLUP226(t *testing.T) {
	t.Parallel()

	var nilMismatch *AutoReceiveMismatchError
	var nilFailedGen *AutoReceiveFailedGenerationMismatchError

	mustNotPanic := func(name string, fn func()) {
		t.Helper()
		defer func() {
			if r := recover(); r != nil {
				t.Fatalf("%s panicked: %v", name, r)
			}
		}()
		fn()
	}

	mustNotPanic("nil-receiver methods", func() {
		if got := nilMismatch.Error(); got != "<nil>" {
			t.Fatalf("(*AutoReceiveMismatchError)(nil).Error() = %q, want %q", got, "<nil>")
		}
		if got := nilMismatch.Unwrap(); got != nil {
			t.Fatalf("(*AutoReceiveMismatchError)(nil).Unwrap() = %v, want nil", got)
		}
		if got := nilFailedGen.Error(); got != "<nil>" {
			t.Fatalf("(*AutoReceiveFailedGenerationMismatchError)(nil).Error() = %q, want %q", got, "<nil>")
		}
		if got := nilFailedGen.Unwrap(); got != nil {
			t.Fatalf("(*AutoReceiveFailedGenerationMismatchError)(nil).Unwrap() = %v, want nil", got)
		}
	})

	// fmt recovers a nil-pointer panic in Error and prints "<nil>"; the guard
	// keeps that output unchanged.
	for _, err := range []error{nilMismatch, nilFailedGen} {
		if got := fmt.Sprint(err); got != "<nil>" {
			t.Fatalf("fmt.Sprint(%T(nil)) = %q, want %q", err, got, "<nil>")
		}
	}

	cases := []struct {
		name string
		err  error
		want bool
	}{
		{"typed-nil mismatch", nilMismatch, true},
		{"wrapped typed-nil mismatch", fmt.Errorf("w: %w", nilMismatch), true},
		{"sliceErr of typed-nil mismatch", sliceErr{io.EOF, nilMismatch}, true},
		{"body wraps typed-nil mismatch", UncommittedBodyError(nilMismatch), true},
		{"typed-nil failed-generation", nilFailedGen, false},
		{"wrapped typed-nil failed-generation", fmt.Errorf("w: %w", nilFailedGen), false},
		{"sliceErr verdict + typed-nil failed-generation", sliceErr{ErrABHashInvalid, nilFailedGen}, false},
		{"body wraps typed-nil failed-generation", UncommittedBodyError(nilFailedGen), false},
	}
	for _, tc := range cases {
		tc := tc
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			if got := isValidationErrorNoPanic(t, tc.err); got != tc.want {
				t.Fatalf("IsValidationError(%s) = %v, want %v", tc.name, got, tc.want)
			}
		})
	}

	mustNotPanic("sibling classifiers", func() {
		if IsInternalError(nilMismatch) || IsInternalError(nilFailedGen) {
			t.Fatalf("typed-nil auto-receive errors must not be internal errors")
		}
		if !IsBodyDeliveryError(UncommittedBodyError(nilMismatch)) {
			t.Fatalf("UncommittedBodyError(typed-nil mismatch) must be a body-delivery error")
		}
		if got := UncommittedBodyError(nilFailedGen); got != error(nilFailedGen) || IsBodyDeliveryError(got) {
			t.Fatalf("UncommittedBodyError(typed-nil failed-generation) must return its input unchanged")
		}
	})
}
