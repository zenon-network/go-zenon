package vmerr

import (
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"regexp"
	"runtime"
	"strings"
	"testing"
)

// declaredContractSentinels parses the "VM & Embedded Contract error sentinels"
// var block of errors.go and returns every declared sentinel name, in order.
// It fails the test if the block cannot be found, so a structural edit of
// errors.go cannot silently disable the coverage check.
func declaredContractSentinels(t *testing.T) []string {
	t.Helper()
	raw, err := os.ReadFile(siblingSource(t, "errors.go"))
	if err != nil {
		t.Fatalf("read errors.go: %v", err)
	}
	src := string(raw)
	start := strings.Index(src, "// VM & Embedded Contract error sentinels")
	if start < 0 {
		t.Fatal("contract sentinel block comment not found in errors.go")
	}
	block := src[start:]
	open := strings.Index(block, "var (")
	if open < 0 {
		t.Fatal("var block after contract sentinel comment not found")
	}
	block = block[open:]
	closeIdx := strings.Index(block, "\n)")
	if closeIdx < 0 {
		t.Fatal("contract sentinel var block is not closed")
	}
	block = block[:closeIdx]
	return parseSentinelNames(t, block, "errors.go contract sentinel block")
}

// listedContractRefusals parses the deterministicContractRefusals var block of
// refusals.go and returns the identifier names on the allowlist.
func listedContractRefusals(t *testing.T) []string {
	t.Helper()
	raw, err := os.ReadFile(siblingSource(t, "refusals.go"))
	if err != nil {
		t.Fatalf("read refusals.go: %v", err)
	}
	src := string(raw)
	start := strings.Index(src, "var deterministicContractRefusals")
	if start < 0 {
		t.Fatal("deterministicContractRefusals not found in refusals.go")
	}
	block := src[start:]
	open := strings.Index(block, "{")
	closeIdx := strings.Index(block[open:], "}")
	if open < 0 || closeIdx < 0 {
		t.Fatal("deterministicContractRefusals block is not closed")
	}
	block = block[open : open+closeIdx]
	return parseSentinelNames(t, block, "refusals.go deterministicContractRefusals")
}

func parseSentinelNames(t *testing.T, block, what string) []string {
	t.Helper()
	re := regexp.MustCompile(`^\s*(Err\w+)\s*(?:,|=)`)
	var names []string
	for _, line := range strings.Split(block, "\n") {
		line = strings.TrimRight(line, " \t")
		if m := re.FindStringSubmatch(line); m != nil {
			names = append(names, m[1])
		}
	}
	if len(names) == 0 {
		t.Fatalf("no sentinel names parsed from %s", what)
	}
	return names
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
