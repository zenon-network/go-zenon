package vm

import (
	"errors"
	"fmt"
	"go/ast"
	"go/parser"
	"go/token"
	"testing"

	"github.com/zenon-network/go-zenon/vm/constants"
)

var nonContractExecutionSentinels = map[string]bool{
	"ErrVmRunPanic":                     true,
	"ErrAutoReceiveChangesHashMismatch": true,
	"ErrAutoReceiveHashMismatch":        true,
}

// Every other errors.New sentinel in vm/constants/errors.go is a deterministic
// embedded/descendant verdict and must be listed explicitly. Adding a different
// kind of local failure requires adding an exclusion here after review, rather
// than silently acquiring candidate-verdict semantics.
func TestDeterministicEmbeddedErrorsListsEverySentinel(t *testing.T) {
	fset := token.NewFileSet()
	file, err := parser.ParseFile(fset, "constants/errors.go", nil, 0)
	if err != nil {
		t.Fatal(err)
	}
	declared := make(map[string]struct{})
	for _, decl := range file.Decls {
		gen, ok := decl.(*ast.GenDecl)
		if !ok || gen.Tok != token.VAR {
			continue
		}
		for _, spec := range gen.Specs {
			valueSpec := spec.(*ast.ValueSpec)
			for i, name := range valueSpec.Names {
				if nonContractExecutionSentinels[name.Name] {
					continue
				}
				if i >= len(valueSpec.Values) {
					continue
				}
				call, ok := valueSpec.Values[i].(*ast.CallExpr)
				if !ok {
					continue
				}
				selector, ok := call.Fun.(*ast.SelectorExpr)
				if !ok || selector.Sel.Name != "New" {
					continue
				}
				pkg, ok := selector.X.(*ast.Ident)
				if ok && pkg.Name == "errors" {
					declared[name.Name] = struct{}{}
				}
			}
		}
	}
	classifierFile, err := parser.ParseFile(fset, "embedded_execution_errors.go", nil, 0)
	if err != nil {
		t.Fatal(err)
	}
	listed := make(map[string]int)
	ast.Inspect(classifierFile, func(node ast.Node) bool {
		selector, ok := node.(*ast.SelectorExpr)
		if !ok {
			return true
		}
		pkg, ok := selector.X.(*ast.Ident)
		if ok && pkg.Name == "constants" {
			listed[selector.Sel.Name]++
		}
		return true
	})
	if len(declared) == 0 || len(declared) != len(deterministicEmbeddedExecutionErrors) || len(listed) != len(declared) {
		t.Fatalf("classifier has %d entries/%d names, constants/errors.go declares %d contract verdicts", len(deterministicEmbeddedExecutionErrors), len(listed), len(declared))
	}
	for name := range declared {
		if listed[name] != 1 {
			t.Fatalf("declared verdict %s occurs %d times in the classifier", name, listed[name])
		}
	}
	for name := range listed {
		if _, ok := declared[name]; !ok {
			t.Fatalf("classifier names undeclared or excluded verdict %s", name)
		}
	}
	seen := make(map[error]bool, len(deterministicEmbeddedExecutionErrors))
	for _, verdict := range deterministicEmbeddedExecutionErrors {
		if verdict == nil || seen[verdict] {
			t.Fatalf("classifier lists %v twice, so a declared verdict is missing", verdict)
		}
		seen[verdict] = true
	}
}

func TestIsDeterministicEmbeddedExecutionError(t *testing.T) {
	for _, verdict := range []error{
		constants.ErrPermissionDenied,
		constants.ErrNothingToWithdraw,
		constants.ReclaimNotDue,
		fmt.Errorf("method detail: %w", constants.ErrForbiddenParam),
	} {
		if !isDeterministicEmbeddedExecutionError(verdict) {
			t.Fatalf("contract verdict not recognized: %v", verdict)
		}
	}
	for _, err := range []error{
		nil,
		constants.ErrVmRunPanic,
		constants.ErrAutoReceiveChangesHashMismatch,
		constants.ErrAutoReceiveHashMismatch,
		errors.New("leveldb: injected read failure"),
		errors.New("abi: cannot decode stored bytes"),
	} {
		if isDeterministicEmbeddedExecutionError(err) {
			t.Fatalf("local/unknown failure must remain unclassified: %v", err)
		}
	}
}
