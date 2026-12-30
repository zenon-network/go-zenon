package dag_test

import (
	"bytes"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"os"
	"os/exec"
	"path/filepath"
	"slices"
	"strings"
	"testing"
)

type goListPkg struct {
	ImportPath   string   `json:"ImportPath"`
	Standard     bool     `json:"Standard"`
	Imports      []string `json:"Imports"`
	TestImports  []string `json:"TestImports"`
	XTestImports []string `json:"XTestImports"`
}

// subsystemLayer maps the first path segment under internal/ to its declared
// topological layer L0..L9 from spec/02 §2.
var subsystemLayer = map[string]int{
	"common":    0,
	"crypto":    0,
	"types":     1,
	"storage":   1,
	"codec":     2,
	"nom":       2,
	"wallet":    2,
	"p2p":       2,
	"pow":       3,
	"chain":     4,
	"consensus": 5,
	"vm":        6,
	"genesis":   7,
	"protocol":  7,
	"pillar":    8,
	"rpc":       8,
	"node":      9,
}

// allowedSameLayerEdges lists the ONLY permitted acyclic same-layer edges
// between distinct subsystems (spec/02 §2).
var allowedSameLayerEdges = map[string][]string{
	"storage": {"types"},  // L1: storage -> types
	"nom":     {"codec"},  // L2: nom -> codec
	"p2p":     {"codec"},  // L2: p2p -> codec
	"rpc":     {"pillar"}, // L8: rpc -> pillar
}

// stdlibOnlySubsystems lists consensus and core internal subsystems whose
// non-module imports MUST come exclusively from the Go standard library (spec/02 §3.2),
// subject only to narrowly vetted exceptions in allowedExternalImports.
var stdlibOnlySubsystems = map[string]bool{
	"common":    true,
	"crypto":    true,
	"types":     true,
	"codec":     true,
	"nom":       true,
	"wallet":    true,
	"pow":       true,
	"consensus": true,
	"vm":        true,
	"genesis":   true,
}

// allowedExternalImports lists narrowly vetted external imports allowed in
// non-consensus subsystems. Consensus subsystems (common, crypto, types, codec,
// nom, pow, consensus, vm, genesis) have no exceptions.
var allowedExternalImports = map[string][]string{
	"wallet": {"golang.org/x/crypto/argon2"}, // L2 non-consensus keyfile KDF (#188)
}

func findModuleRoot(t *testing.T) string {
	t.Helper()
	dir, err := os.Getwd()
	if err != nil {
		t.Fatalf("os.Getwd: %v", err)
	}
	for {
		if _, err := os.Stat(filepath.Join(dir, "go.mod")); err == nil {
			return dir
		}
		parent := filepath.Dir(dir)
		if parent == dir {
			t.Fatal("could not locate go.mod above working directory")
		}
		dir = parent
	}
}

func loadModulePath(t *testing.T, root string) string {
	t.Helper()
	cmd := exec.Command("go", "list", "-m", "-f", "{{.Path}}")
	cmd.Dir = root
	out, err := cmd.CombinedOutput()
	if err != nil {
		t.Fatalf("go list -m failed: %v\n%s", err, out)
	}
	return strings.TrimSpace(string(out))
}

func loadStdlibSet(t *testing.T, root string) map[string]bool {
	t.Helper()
	cmd := exec.Command("go", "list", "std")
	cmd.Dir = root
	out, err := cmd.CombinedOutput()
	if err != nil {
		t.Fatalf("go list std failed: %v\n%s", err, out)
	}
	set := make(map[string]bool, 512)
	for _, line := range strings.Split(string(out), "\n") {
		p := strings.TrimSpace(line)
		if p != "" {
			set[p] = true
		}
	}
	return set
}

func loadWorkspacePackages(t *testing.T, root string) []goListPkg {
	t.Helper()
	cmd := exec.Command("go", "list", "-json", "./...")
	cmd.Dir = root
	out, err := cmd.CombinedOutput()
	if err != nil {
		t.Fatalf("go list -json ./... failed: %v\n%s", err, out)
	}

	var pkgs []goListPkg
	dec := json.NewDecoder(bytes.NewReader(out))
	for {
		var p goListPkg
		if err := dec.Decode(&p); err != nil {
			if errors.Is(err, io.EOF) {
				break
			}
			t.Fatalf("decoding go list -json output: %v", err)
		}
		pkgs = append(pkgs, p)
	}
	return pkgs
}

// parseInternalSubsystem extracts the first segment after "<module>/internal/".
// Returns ("", false) if importPath is not under "<module>/internal/".
func parseInternalSubsystem(modulePath, importPath string) (string, bool) {
	prefix := modulePath + "/internal/"
	if !strings.HasPrefix(importPath, prefix) {
		return "", false
	}
	rest := strings.TrimPrefix(importPath, prefix)
	if rest == "" {
		return "", false
	}
	if idx := strings.IndexByte(rest, '/'); idx >= 0 {
		return rest[:idx], true
	}
	return rest, true
}

func isSameLayerAllowed(srcSub, dstSub string) bool {
	if srcSub == dstSub {
		return true
	}
	return slices.Contains(allowedSameLayerEdges[srcSub], dstSub)
}

func validatePackageGraph(modulePath string, pkgs []goListPkg, stdlib map[string]bool) []string {
	var violations []string
	modPrefix := modulePath + "/"

	checkEdge := func(srcPkg, srcSub string, srcLayer int, dep, edgeKind string) {
		// External (non-module) import check
		if !strings.HasPrefix(dep, modPrefix) && dep != modulePath {
			if stdlibOnlySubsystems[srcSub] && !stdlib[dep] && !slices.Contains(allowedExternalImports[srcSub], dep) {
				violations = append(violations, fmt.Sprintf(
					"%s (%s, L%d): forbidden non-stdlib import %q in stdlib-only subsystem %q",
					srcPkg, edgeKind, srcLayer, dep, srcSub,
				))
			}
			return
		}

		// No internal package may import cmd/* or test/* (or module root).
		dstSub, isInternal := parseInternalSubsystem(modulePath, dep)
		if !isInternal {
			violations = append(violations, fmt.Sprintf(
				"%s (%s, L%d): internal package may not import non-internal module package %q",
				srcPkg, edgeKind, srcLayer, dep,
			))
			return
		}

		dstLayer, known := subsystemLayer[dstSub]
		if !known {
			violations = append(violations, fmt.Sprintf(
				"%s (%s, L%d): imports undeclared internal subsystem %q (%s)",
				srcPkg, edgeKind, srcLayer, dstSub, dep,
			))
			return
		}

		if dstLayer > srcLayer {
			violations = append(violations, fmt.Sprintf(
				"%s (%s, L%d): upward layer import %q (%s, L%d)",
				srcPkg, edgeKind, srcLayer, dep, dstSub, dstLayer,
			))
			return
		}

		if dstLayer == srcLayer && !isSameLayerAllowed(srcSub, dstSub) {
			violations = append(violations, fmt.Sprintf(
				"%s (%s, L%d): forbidden same-layer import %q (%s -> %s not in allowed acyclic edges)",
				srcPkg, edgeKind, srcLayer, dep, srcSub, dstSub,
			))
		}
	}

	// Build internal production adjacency graph for cycle verification.
	adj := make(map[string][]string)

	for _, pkg := range pkgs {
		if pkg.ImportPath == modulePath+"/internal" {
			violations = append(violations, fmt.Sprintf(
				"%s: undeclared package directly under internal/ (must reside in a declared L0..L9 subsystem)",
				pkg.ImportPath,
			))
			continue
		}
		srcSub, isInternal := parseInternalSubsystem(modulePath, pkg.ImportPath)
		if !isInternal {
			continue
		}
		srcLayer, known := subsystemLayer[srcSub]
		if !known {
			violations = append(violations, fmt.Sprintf(
				"%s: undeclared internal subsystem %q (not in spec/02 §2 L0..L9 table)",
				pkg.ImportPath, srcSub,
			))
			continue
		}

		for _, dep := range pkg.Imports {
			checkEdge(pkg.ImportPath, srcSub, srcLayer, dep, "import")
			if _, ok := parseInternalSubsystem(modulePath, dep); ok {
				if !slices.Contains(adj[pkg.ImportPath], dep) {
					adj[pkg.ImportPath] = append(adj[pkg.ImportPath], dep)
				}
			}
		}

		// Enforce layer DAG and stdlib-only boundary on TestImports and XTestImports
		// across ALL layers L0..L9 (ensuring L8 tests cannot import L9/cmd/* and L9
		// tests cannot import cmd/*), and verify TestImports introduce no cycles.
		for _, dep := range pkg.TestImports {
			checkEdge(pkg.ImportPath, srcSub, srcLayer, dep, "test-import")
			if _, ok := parseInternalSubsystem(modulePath, dep); ok {
				if !slices.Contains(adj[pkg.ImportPath], dep) {
					adj[pkg.ImportPath] = append(adj[pkg.ImportPath], dep)
				}
			}
		}
		for _, dep := range pkg.XTestImports {
			checkEdge(pkg.ImportPath, srcSub, srcLayer, dep, "xtest-import")
			if _, ok := parseInternalSubsystem(modulePath, dep); ok {
				xNode := pkg.ImportPath + "_test"
				if !slices.Contains(adj[xNode], dep) {
					adj[xNode] = append(adj[xNode], dep)
				}
			}
		}
	}

	// Verify the production internal package graph is strictly acyclic via DFS.
	const (
		unvisited = 0
		visiting  = 1
		visited   = 2
	)
	color := make(map[string]int, len(adj))
	nodes := make([]string, 0, len(adj))
	for k := range adj {
		nodes = append(nodes, k)
	}
	slices.Sort(nodes)

	var dfs func(u string, stack []string)
	dfs = func(u string, stack []string) {
		color[u] = visiting
		for _, v := range adj[u] {
			if color[v] == visiting {
				violations = append(violations, fmt.Sprintf(
					"cycle detected in internal package graph: %s -> %s",
					strings.Join(append(stack, u), " -> "), v,
				))
				continue
			}
			if color[v] == unvisited {
				dfs(v, append(stack, u))
			}
		}
		color[u] = visited
	}
	for _, n := range nodes {
		if color[n] == unvisited {
			dfs(n, nil)
		}
	}

	return violations
}

func TestPackageLayerDAGAndStdlibBoundaries(t *testing.T) {
	root := findModuleRoot(t)
	modulePath := loadModulePath(t, root)
	stdlib := loadStdlibSet(t, root)
	pkgs := loadWorkspacePackages(t, root)

	if len(pkgs) == 0 {
		t.Fatal("go list -json ./... returned zero packages")
	}

	// Verify we actually inspected Phase 0 packages.
	foundInternal := 0
	for _, p := range pkgs {
		if _, ok := parseInternalSubsystem(modulePath, p.ImportPath); ok {
			foundInternal++
		}
	}
	if foundInternal == 0 {
		t.Fatal("expected at least one internal/... package in workspace")
	}

	violations := validatePackageGraph(modulePath, pkgs, stdlib)
	if len(violations) > 0 {
		t.Fatalf("DAG / dependency boundary violations (%d):\n  - %s",
			len(violations), strings.Join(violations, "\n  - "))
	}
	t.Logf("verified %d workspace packages (%d internal) against L0..L9 DAG and stdlib boundaries", len(pkgs), foundInternal)
}

func TestDAGValidatorCatchesViolations(t *testing.T) {
	t.Parallel()

	const mod = "github.com/zenon-network/go-zenon-v1"
	stdlib := map[string]bool{
		"bytes":   true,
		"errors":  true,
		"testing": true,
	}

	// Allowed graph (including all 4 permitted same-layer edges & non-stdlib deps in storage/p2p) must pass cleanly.
	validGraph := []goListPkg{
		{ImportPath: mod + "/internal/common", Imports: []string{"errors"}, TestImports: []string{"testing"}},
		{ImportPath: mod + "/internal/crypto", Imports: []string{"bytes"}, TestImports: []string{"testing"}},
		{ImportPath: mod + "/internal/types", Imports: []string{mod + "/internal/common", mod + "/internal/crypto"}},
		{ImportPath: mod + "/internal/storage", Imports: []string{mod + "/internal/types", "github.com/cockroachdb/pebble/v2"}},
		{ImportPath: mod + "/internal/codec/rlp", Imports: []string{mod + "/internal/common"}},
		{ImportPath: mod + "/internal/nom", Imports: []string{mod + "/internal/types", mod + "/internal/codec/rlp"}},
		{ImportPath: mod + "/internal/wallet", Imports: []string{mod + "/internal/crypto", mod + "/internal/types", "golang.org/x/crypto/argon2"}},
		{ImportPath: mod + "/internal/p2p/libp2p", Imports: []string{mod + "/internal/codec/rlp", "github.com/libp2p/go-libp2p"}},
		{ImportPath: mod + "/internal/pillar", Imports: []string{mod + "/internal/nom"}, TestImports: []string{mod + "/internal/nom", "testing"}},
		{ImportPath: mod + "/internal/rpc", Imports: []string{mod + "/internal/pillar"}, XTestImports: []string{mod + "/internal/rpc", mod + "/internal/pillar", "testing"}},
		{ImportPath: mod + "/internal/node", Imports: []string{mod + "/internal/rpc"}, TestImports: []string{mod + "/internal/pillar", "testing"}},
	}
	if v := validatePackageGraph(mod, validGraph, stdlib); len(v) != 0 {
		t.Fatalf("valid graph reported unexpected violations: %v", v)
	}

	cases := []struct {
		name string
		pkgs []goListPkg
		want string
	}{
		{
			name: "upward_prod_import",
			pkgs: []goListPkg{{ImportPath: mod + "/internal/types", Imports: []string{mod + "/internal/nom"}}},
			want: "upward layer import",
		},
		{
			name: "forbidden_same_layer_L0_crypto_to_common",
			pkgs: []goListPkg{{ImportPath: mod + "/internal/crypto", Imports: []string{mod + "/internal/common"}}},
			want: "forbidden same-layer import",
		},
		{
			name: "forbidden_same_layer_L0_common_to_crypto",
			pkgs: []goListPkg{{ImportPath: mod + "/internal/common", Imports: []string{mod + "/internal/crypto"}}},
			want: "forbidden same-layer import",
		},
		{
			name: "forbidden_same_layer_L1_types_to_storage",
			pkgs: []goListPkg{{ImportPath: mod + "/internal/types", Imports: []string{mod + "/internal/storage"}}},
			want: "forbidden same-layer import",
		},
		{
			name: "forbidden_same_layer_L2_codec_to_nom",
			pkgs: []goListPkg{{ImportPath: mod + "/internal/codec/abi", Imports: []string{mod + "/internal/nom"}}},
			want: "forbidden same-layer import",
		},
		{
			name: "forbidden_same_layer_L8_pillar_to_rpc",
			pkgs: []goListPkg{{ImportPath: mod + "/internal/pillar", Imports: []string{mod + "/internal/rpc"}}},
			want: "forbidden same-layer import",
		},
		{
			name: "upward_test_import_L6_to_L9",
			pkgs: []goListPkg{{ImportPath: mod + "/internal/vm/verifier", TestImports: []string{mod + "/internal/node"}}},
			want: "upward layer import",
		},
		{
			name: "upward_xtest_import_L7_to_L8",
			pkgs: []goListPkg{{ImportPath: mod + "/internal/protocol", XTestImports: []string{mod + "/internal/rpc"}}},
			want: "upward layer import",
		},
		{
			name: "third_party_dep_in_stdlib_only_crypto",
			pkgs: []goListPkg{{ImportPath: mod + "/internal/crypto", Imports: []string{"golang.org/x/crypto/ripemd160"}}},
			want: "forbidden non-stdlib import",
		},
		{
			name: "argon2_still_forbidden_in_consensus_crypto",
			pkgs: []goListPkg{{ImportPath: mod + "/internal/crypto", Imports: []string{"golang.org/x/crypto/argon2"}}},
			want: "forbidden non-stdlib import",
		},
		{
			name: "unlisted_third_party_dep_in_wallet",
			pkgs: []goListPkg{{ImportPath: mod + "/internal/wallet", Imports: []string{"github.com/stretchr/testify/require"}}},
			want: "forbidden non-stdlib import",
		},
		{
			name: "unlisted_xcrypto_sibling_in_wallet",
			pkgs: []goListPkg{{ImportPath: mod + "/internal/wallet", Imports: []string{"golang.org/x/crypto/ssh"}}},
			want: "forbidden non-stdlib import",
		},
		{
			name: "unlisted_xcrypto_blake2b_in_wallet",
			pkgs: []goListPkg{{ImportPath: mod + "/internal/wallet", Imports: []string{"golang.org/x/crypto/blake2b"}}},
			want: "forbidden non-stdlib import",
		},
		{
			name: "cgo_in_wallet",
			pkgs: []goListPkg{{ImportPath: mod + "/internal/wallet", Imports: []string{"C"}}},
			want: "forbidden non-stdlib import",
		},
		{
			name: "cgo_in_stdlib_only_vm",
			pkgs: []goListPkg{{ImportPath: mod + "/internal/vm", Imports: []string{"C"}}},
			want: "forbidden non-stdlib import",
		},
		{
			name: "third_party_test_dep_in_stdlib_only_common",
			pkgs: []goListPkg{{ImportPath: mod + "/internal/common", TestImports: []string{"github.com/stretchr/testify/require"}}},
			want: "forbidden non-stdlib import",
		},
		{
			name: "undeclared_internal_subsystem",
			pkgs: []goListPkg{{ImportPath: mod + "/internal/mystery", Imports: []string{"errors"}}},
			want: "undeclared internal subsystem",
		},
		{
			name: "internal_importing_cmd",
			pkgs: []goListPkg{{ImportPath: mod + "/internal/node", Imports: []string{mod + "/cmd/znnd"}}},
			want: "non-internal module package",
		},
		{
			name: "package_directly_under_internal",
			pkgs: []goListPkg{{ImportPath: mod + "/internal", Imports: []string{"errors"}}},
			want: "directly under internal/",
		},
		{
			name: "intra_subsystem_cycle",
			pkgs: []goListPkg{
				{ImportPath: mod + "/internal/codec/a", Imports: []string{mod + "/internal/codec/b"}},
				{ImportPath: mod + "/internal/codec/b", Imports: []string{mod + "/internal/codec/a"}},
			},
			want: "cycle detected",
		},
		{
			name: "upward_test_import_L8_to_L9",
			pkgs: []goListPkg{{ImportPath: mod + "/internal/pillar", TestImports: []string{mod + "/internal/node"}}},
			want: "upward layer import",
		},
		{
			name: "upward_xtest_import_L8_to_L9",
			pkgs: []goListPkg{{ImportPath: mod + "/internal/rpc", XTestImports: []string{mod + "/internal/node"}}},
			want: "upward layer import",
		},
		{
			name: "L8_test_importing_cmd",
			pkgs: []goListPkg{{ImportPath: mod + "/internal/rpc", TestImports: []string{mod + "/cmd/znnd"}}},
			want: "non-internal module package",
		},
		{
			name: "L9_test_importing_cmd",
			pkgs: []goListPkg{{ImportPath: mod + "/internal/node", TestImports: []string{mod + "/cmd/znnd"}}},
			want: "non-internal module package",
		},
		{
			name: "L9_xtest_importing_cmd",
			pkgs: []goListPkg{{ImportPath: mod + "/internal/node", XTestImports: []string{mod + "/cmd/znnd"}}},
			want: "non-internal module package",
		},
		{
			name: "test_import_cycle",
			pkgs: []goListPkg{
				{ImportPath: mod + "/internal/codec/a", TestImports: []string{mod + "/internal/codec/b"}},
				{ImportPath: mod + "/internal/codec/b", Imports: []string{mod + "/internal/codec/a"}},
			},
			want: "cycle detected",
		},
	}

	for _, tc := range cases {
		v := validatePackageGraph(mod, tc.pkgs, stdlib)
		if len(v) == 0 {
			t.Fatalf("%s: expected violation containing %q, got none", tc.name, tc.want)
		}
		joined := strings.Join(v, "; ")
		if !strings.Contains(joined, tc.want) {
			t.Fatalf("%s: got %q, want substring %q", tc.name, joined, tc.want)
		}
	}
}
