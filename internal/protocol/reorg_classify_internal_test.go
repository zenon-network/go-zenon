package protocol

import (
	"context"
	"errors"
	"fmt"
	"io"
	"testing"

	"github.com/zenon-network/go-zenon-v1/internal/vm/vmerr"
)

// lup226SliceErr is a value-type, non-comparable error (slice kind).
type lup226SliceErr []error

func (e lup226SliceErr) Error() string   { return fmt.Sprintf("lup226 slice error (%d)", len(e)) }
func (e lup226SliceErr) Unwrap() []error { return []error(e) }

// lup226IfaceFieldErr reports Comparable()==true via reflect, but hashing it
// panics when inner holds a non-comparable value.
type lup226IfaceFieldErr struct{ inner error }

func (e lup226IfaceFieldErr) Error() string { return "lup226 iface field error" }
func (e lup226IfaceFieldErr) Unwrap() error { return e.inner }

// TestIsValidationRejectionNonComparableErrorsLUP226 covers the production
// caller of vmerr.IsValidationError (Issue #75, LUP-226): classifying a
// non-comparable error must not panic, and must keep the same verdict.
func TestIsValidationRejectionNonComparableErrorsLUP226(t *testing.T) {
	t.Parallel()

	cases := []struct {
		name string
		err  error
		want bool
	}{
		{"slice verdict", lup226SliceErr{io.EOF, vmerr.ErrABHashInvalid}, true},
		{"slice non-verdict", lup226SliceErr{io.EOF}, false},
		{"iface-field trap verdict", lup226IfaceFieldErr{inner: lup226SliceErr{vmerr.ErrMSignatureInvalid}}, true},
		{"iface-field trap non-verdict", lup226IfaceFieldErr{inner: lup226SliceErr{io.EOF}}, false},
		{"body-delivery wraps non-comparable non-verdict", vmerr.UncommittedBodyError(lup226SliceErr{io.EOF}), true},
		{"slice verdict + internal", lup226SliceErr{vmerr.ErrABHashInvalid, vmerr.ErrVerifierInternal}, false},
		{"slice verdict + context canceled", lup226SliceErr{vmerr.ErrABHashInvalid, context.Canceled}, false},
		{"slice batch non-contiguous", lup226SliceErr{ErrBatchNonContiguous}, true},
		{"joined non-comparable verdict", errors.Join(io.EOF, lup226SliceErr{vmerr.ErrMHashInvalid}), true},
	}
	for _, tc := range cases {
		tc := tc
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			defer func() {
				if r := recover(); r != nil {
					t.Fatalf("isValidationRejection(%T) panicked: %v", tc.err, r)
				}
			}()
			if got := isValidationRejection(tc.err); got != tc.want {
				t.Fatalf("isValidationRejection(%T) = %v, want %v", tc.err, got, tc.want)
			}
		})
	}
}
