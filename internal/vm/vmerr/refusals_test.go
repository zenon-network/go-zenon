package vmerr

import (
	"errors"
	"fmt"
	"go/ast"
	"go/parser"
	"go/token"
	"os"
	"path/filepath"
	"runtime"
	"strings"
	"testing"
)

// varBlockNames parses a Go source file with go/parser and returns every
// identifier declared in the var block selected by marker — either the var
// declaration carrying that name or a var block whose doc comment contains
// it. Parsing (not line matching) means typed declarations
// (`ErrProbeTyped error = errors.New(...)`) and grouped declarations are
// covered exactly like plain ones: a probe sentinel added in any form fails
// the coverage test until it gets an explicit refusal decision.
func varBlockNames(t *testing.T, filename, marker, what string) []string {
	t.Helper()
	raw, err := os.ReadFile(siblingSource(t, filename))
	if err != nil {
		t.Fatalf("read %s: %v", filename, err)
	}
	fset := token.NewFileSet()
	file, err := parser.ParseFile(fset, filename, raw, parser.ParseComments)
	if err != nil {
		t.Fatalf("parse %s: %v", filename, err)
	}
	for _, decl := range file.Decls {
		gd, ok := decl.(*ast.GenDecl)
		if !ok || gd.Tok != token.VAR {
			continue
		}
		match := gd.Doc != nil && strings.Contains(gd.Doc.Text(), marker)
		for _, spec := range gd.Specs {
			if vs, ok := spec.(*ast.ValueSpec); ok {
				for _, name := range vs.Names {
					if name.Name == marker {
						match = true
					}
				}
			}
		}
		if !match {
			continue
		}
		var names []string
		for _, spec := range gd.Specs {
			vs, ok := spec.(*ast.ValueSpec)
			if !ok {
				t.Fatalf("%s: unexpected non-ValueSpec at %s", what, fset.Position(spec.Pos()))
			}
			for _, name := range vs.Names {
				names = append(names, name.Name)
			}
		}
		if len(names) == 0 {
			t.Fatalf("no sentinel names parsed from %s", what)
		}
		return names
	}
	t.Fatalf("%s not found in %s", marker, filename)
	return nil
}

// declaredContractSentinels returns every sentinel declared in the "VM &
// Embedded Contract error sentinels" var block of errors.go, in source order.
// It fails the test if the block cannot be found, so a structural edit of
// errors.go cannot silently disable the coverage check.
func declaredContractSentinels(t *testing.T) []string {
	t.Helper()
	return varBlockNames(t, "errors.go", "VM & Embedded Contract error sentinels",
		"errors.go contract sentinel block")
}

// listedContractRefusals returns the identifier names on the
// deterministicContractRefusals allowlist of refusals.go, in source order.
// The allowlist is a composite literal, so this walks the AST of the
// initializer instead of the declaration names; every element must be a
// plain identifier.
func listedContractRefusals(t *testing.T) []string {
	t.Helper()
	raw, err := os.ReadFile(siblingSource(t, "refusals.go"))
	if err != nil {
		t.Fatalf("read refusals.go: %v", err)
	}
	fset := token.NewFileSet()
	file, err := parser.ParseFile(fset, "refusals.go", raw, parser.ParseComments)
	if err != nil {
		t.Fatalf("parse refusals.go: %v", err)
	}
	for _, decl := range file.Decls {
		gd, ok := decl.(*ast.GenDecl)
		if !ok || gd.Tok != token.VAR {
			continue
		}
		for _, spec := range gd.Specs {
			vs, ok := spec.(*ast.ValueSpec)
			if !ok || len(vs.Names) != 1 || vs.Names[0].Name != "deterministicContractRefusals" {
				continue
			}
			if len(vs.Values) != 1 {
				t.Fatalf("deterministicContractRefusals: expected exactly one initializer")
			}
			lit, ok := vs.Values[0].(*ast.CompositeLit)
			if !ok {
				t.Fatalf("deterministicContractRefusals: initializer is %T, want composite literal", vs.Values[0])
			}
			var names []string
			for _, elt := range lit.Elts {
				ident, ok := elt.(*ast.Ident)
				if !ok {
					t.Fatalf("deterministicContractRefusals element at %s is %T, want plain identifier",
						fset.Position(elt.Pos()), elt)
				}
				names = append(names, ident.Name)
			}
			if len(names) == 0 {
				t.Fatal("no sentinel names parsed from deterministicContractRefusals")
			}
			return names
		}
	}
	t.Fatal("deterministicContractRefusals not found in refusals.go")
	return nil
}

func siblingSource(t *testing.T, name string) string {
	t.Helper()
	_, file, _, ok := runtime.Caller(0)
	if !ok {
		t.Fatal("runtime.Caller failed")
	}
	return filepath.Join(filepath.Dir(file), name)
}

// excludedContractSentinels records the explicit non-refusal decisions for
// sentinels declared in the contract block. Every entry needs a reason; a new
// sentinel added to errors.go fails TestDeterministicContractRefusalsCoverEveryDeclaredSentinel
// until it lands either in deterministicContractRefusals or here.
var excludedContractSentinels = map[string]string{
	"ErrVmRunPanic":                     "panic-recovery sentinel, not a contract refusal",
	"ErrAutoReceiveChangesHashMismatch": "auto-receive comparison sentinel, not a contract refusal",
	"ErrAutoReceiveHashMismatch":        "auto-receive comparison sentinel, not a contract refusal",
}

// TestDeterministicContractRefusalsCoverEveryDeclaredSentinel is the issue
// #373 completeness gate: every sentinel declared in the contract-sentinel
// block of errors.go must be an explicit, tested decision — on the
// deterministic refusal allowlist or in excludedContractSentinels with a
// reason. A refusal added without deciding fails this test.
func TestDeterministicContractRefusalsCoverEveryDeclaredSentinel(t *testing.T) {
	t.Parallel()

	declared := declaredContractSentinels(t)
	listed := listedContractRefusals(t)

	listedSet := make(map[string]bool, len(listed))
	for _, name := range listed {
		if listedSet[name] {
			t.Errorf("deterministicContractRefusals lists %s twice", name)
		}
		listedSet[name] = true
	}
	declaredSet := make(map[string]bool, len(declared))
	for _, name := range declared {
		declaredSet[name] = true
	}

	for _, name := range declared {
		onList := listedSet[name]
		excluded := excludedContractSentinels[name] != ""
		switch {
		case onList && excluded:
			t.Errorf("%s is both allowlisted and excluded; keep exactly one decision", name)
		case !onList && !excluded:
			t.Errorf("sentinel %s declared in errors.go has no refusal decision: add it to deterministicContractRefusals or excludedContractSentinels (issue #373)", name)
		case excluded:
			if IsDeterministicContractRefusal(excludedSentinelByName(name)) {
				t.Errorf("%s: excluded sentinel must not satisfy IsDeterministicContractRefusal", name)
			}
		}
	}
	for name := range excludedContractSentinels {
		if !declaredSet[name] {
			t.Errorf("excludedContractSentinels entry %s is not declared in the contract block; stale decision?", name)
		}
	}
	for name := range listedSet {
		if !declaredSet[name] {
			t.Errorf("deterministicContractRefusals entry %s is not declared in the contract block; stale entry?", name)
		}
	}

	if len(listed) != len(declared)-len(excludedContractSentinels) {
		t.Errorf("allowlist has %d entries, declared block has %d, exclusions %d: expected %d",
			len(listed), len(declared), len(excludedContractSentinels), len(declared)-len(excludedContractSentinels))
	}

	// Every allowlisted sentinel must actually classify (guards against the
	// predicate and the list drifting apart).
	for i, refusal := range deterministicContractRefusals {
		if !IsDeterministicContractRefusal(refusal) {
			t.Errorf("deterministicContractRefusals[%d] = %v does not classify", i, refusal)
		}
	}
}

// excludedSentinelByName resolves an excluded sentinel identifier to its
// value for behavioral checks.
func excludedSentinelByName(name string) error {
	switch name {
	case "ErrVmRunPanic":
		return ErrVmRunPanic
	case "ErrAutoReceiveChangesHashMismatch":
		return ErrAutoReceiveChangesHashMismatch
	case "ErrAutoReceiveHashMismatch":
		return ErrAutoReceiveHashMismatch
	default:
		return nil
	}
}

func TestIsDeterministicContractRefusal(t *testing.T) {
	t.Parallel()

	refusals := []error{
		ErrPermissionDenied,
		ErrContractMethodNotFound,
		ErrNothingToWithdraw,
		ErrNotEnoughPlasma,
		ErrBridgeHalted,
		ErrABDataTrailingBytes,
	}
	for _, refusal := range refusals {
		if !IsDeterministicContractRefusal(refusal) {
			t.Errorf("IsDeterministicContractRefusal(%v) = false, want true", refusal)
		}
		if !IsDeterministicContractRefusal(fmt.Errorf("wrapped: %w", refusal)) {
			t.Errorf("IsDeterministicContractRefusal(wrapped %v) = false, want true", refusal)
		}
	}

	never := []error{
		nil,
		ErrVmRunPanic,
		ErrAutoReceiveChangesHashMismatch,
		ErrAutoReceiveHashMismatch,
		ErrVerifierInternal,
		InternalError(errors.New("disk io")),
		fmt.Errorf("unknown contract failure"),
		errors.Join(ErrVerifierInternal, ErrPermissionDenied),
	}
	for _, err := range never {
		if IsDeterministicContractRefusal(err) {
			t.Errorf("IsDeterministicContractRefusal(%v) = true, want false", err)
		}
	}
}

func TestIsDeterministicRefusalMismatch(t *testing.T) {
	t.Parallel()

	refusalMismatch := &AutoReceiveMismatchError{
		Cause:   ErrAutoReceiveHashMismatch,
		Detail:  "local contract refused hash-authentic block: address cannot call this method",
		Refusal: ErrPermissionDenied,
	}
	if !IsDeterministicRefusalMismatch(refusalMismatch) {
		t.Error("IsDeterministicRefusalMismatch(refusal mismatch) = false, want true")
	}
	if !IsValidationError(refusalMismatch) {
		t.Error("refusal mismatch must remain a validation error")
	}
	if !errors.Is(refusalMismatch, ErrAutoReceiveHashMismatch) {
		t.Error("refusal mismatch must unwrap to its cause")
	}
	// The momentum-import path wraps block failures in UncommittedBodyError;
	// the lookup must traverse it.
	if !IsDeterministicRefusalMismatch(UncommittedBodyError(refusalMismatch)) {
		t.Error("IsDeterministicRefusalMismatch must traverse UncommittedBodyError")
	}

	plain := NewAutoReceiveMismatchError(ErrAutoReceiveChangesHashMismatch, "external != generated")
	if IsDeterministicRefusalMismatch(plain) {
		t.Error("plain mismatch without Refusal must not be a refusal mismatch")
	}
	if IsDeterministicRefusalMismatch(nil) {
		t.Error("nil must not be a refusal mismatch")
	}
	if IsDeterministicRefusalMismatch(ErrPermissionDenied) {
		t.Error("bare refusal sentinel is not a mismatch")
	}
	// A Refusal outside the allowlist (e.g. a local fault smuggled in) must
	// not classify.
	if IsDeterministicRefusalMismatch(&AutoReceiveMismatchError{Cause: ErrAutoReceiveHashMismatch, Refusal: InternalError(errors.New("io"))}) {
		t.Error("internal-error Refusal must not classify")
	}
}

// A typed-nil *AutoReceiveMismatchError must classify as false, not panic:
// errors.As succeeds on it, and there is no Refusal to inspect.
func TestIsDeterministicRefusalMismatchTypedNil(t *testing.T) {
	var typedNil *AutoReceiveMismatchError
	if IsDeterministicRefusalMismatch(typedNil) {
		t.Error("typed-nil mismatch must not classify as a refusal mismatch")
	}
}
