package main

import (
	"bytes"
	"context"
	"fmt"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"runtime"
	"strings"
	"syscall"
	"testing"
	"time"

	"github.com/zenon-network/go-zenon-v1/internal/chain"
	"github.com/zenon-network/go-zenon-v1/internal/common"
	"github.com/zenon-network/go-zenon-v1/internal/node"
	"github.com/zenon-network/go-zenon-v1/internal/nom"
	"github.com/zenon-network/go-zenon-v1/internal/storage"
	"github.com/zenon-network/go-zenon-v1/internal/storage/pebble"
	"github.com/zenon-network/go-zenon-v1/internal/types"
	"github.com/zenon-network/go-zenon-v1/internal/wallet"
)

func TestSubcommandsVersionLicenseHelp(t *testing.T) {
	for _, tc := range []struct {
		args    []string
		wantRC  int
		wantSub string
	}{
		{[]string{"version"}, 0, "znnd version"},
		{[]string{"--version"}, 0, "znnd version"},
		{[]string{"-v"}, 0, "znnd version"},
		{[]string{"version", "extra"}, 0, "znnd version"},
		{[]string{"version", "version"}, 0, "znnd version"},
		{[]string{"version", "-h"}, 0, "Usage: znnd version"},
		{[]string{"license"}, 0, "MIT License"},
		{[]string{"license", "extra"}, 0, "MIT License"},
		{[]string{"help"}, 0, "Usage: znnd"},
		{[]string{"help", "rollback"}, 0, "Usage: znnd [--config FILE] [--data DIR] rollback"},
		{[]string{"help", "version"}, 0, "Usage: znnd version"},
		{[]string{"h"}, 0, "Usage: znnd"},
		{[]string{"h", "rollback"}, 0, "Usage: znnd [--config FILE] [--data DIR] rollback"},
		{[]string{"h", "version"}, 0, "Usage: znnd version"},
		{[]string{"rollback", "-h"}, 0, "Usage: znnd [--config FILE] [--data DIR] rollback"},
		{[]string{"rollback", "--help"}, 0, "Usage: znnd [--config FILE] [--data DIR] rollback"},
		{[]string{"rollback", "--help", "extra"}, 1, ""},
		{[]string{"rollback", "--nope"}, 1, ""},
		{[]string{"h", "bogus"}, 3, ""},
		{[]string{"--help"}, 0, "Usage: znnd"},
		{[]string{"-h"}, 0, "Usage: znnd"},
		{[]string{"-h", "extra"}, 1, ""},
		{[]string{"--help", "bogus"}, 1, ""},
		{[]string{"-h", "--nope"}, 1, ""},
		{[]string{"bogus"}, 1, ""},
		{[]string{"--unknown-flag"}, 1, ""},
		{[]string{"version", "--nope"}, 1, ""},
		{[]string{"license", "--bad"}, 1, ""},
		{[]string{"help", "--bad"}, 1, ""},
		{[]string{"h", "--bad"}, 1, ""},
		{[]string{"help", "extra"}, 3, ""},
	} {
		var out, errBuf bytes.Buffer
		rc := run(context.Background(), tc.args, &out, &errBuf)
		if rc != tc.wantRC {
			t.Fatalf("args=%v: rc=%d, want %d (stdout=%q stderr=%q)", tc.args, rc, tc.wantRC, out.String(), errBuf.String())
		}
		if tc.wantSub != "" && !strings.Contains(out.String(), tc.wantSub) {
			t.Fatalf("args=%v: stdout %q missing %q", tc.args, out.String(), tc.wantSub)
		}
		if (tc.wantRC == 1 || tc.wantRC == 3) && errBuf.Len() == 0 {
			t.Fatalf("args=%v: expected error message on stderr for exit %d", tc.args, tc.wantRC)
		}
		// Reject unknown flags on subcommands and unknown help topics in buildConfigFromArgs as well (P7-39).
		if tc.wantRC != 0 && len(tc.args) > 1 && (tc.args[0] == "rollback" || tc.args[0] == "version" || tc.args[0] == "license" || tc.args[0] == "help") {
			if out.Len() != 0 {
				t.Fatalf("args=%v: expected empty stdout on rejected subcommand args, got %q", tc.args, out.String())
			}
			var buildErr bytes.Buffer
			if _, _, _, err := buildConfigFromArgs(tc.args, &buildErr); err == nil {
				t.Fatalf("buildConfigFromArgs(%v): expected error for rejected subcommand args", tc.args)
			}
		}
		// Verify --help / -h prints usage ONCE to stdout and nothing to stderr (P7-21).
		if len(tc.args) == 1 && (tc.args[0] == "--help" || tc.args[0] == "-h") {
			if errBuf.Len() != 0 {
				t.Fatalf("args=%v: expected empty stderr (no double usage print), got %q", tc.args, errBuf.String())
			}
			if count := strings.Count(out.String(), "Usage: znnd"); count != 1 {
				t.Fatalf("args=%v: Usage printed %d times, want 1", tc.args, count)
			}
		}
	}
}

func TestLicenseCommandMatchesRootLICENSE(t *testing.T) {
	want, err := os.ReadFile(filepath.Join("..", "..", "LICENSE"))
	if err != nil {
		t.Fatalf("read root LICENSE: %v", err)
	}
	want = bytes.ReplaceAll(want, []byte("\r\n"), []byte("\n"))
	var out, errBuf bytes.Buffer
	rc := run(context.Background(), []string{"license"}, &out, &errBuf)
	if rc != 0 || errBuf.Len() != 0 {
		t.Fatalf("znnd license: rc=%d stderr=%q", rc, errBuf.String())
	}
	if !bytes.Equal(out.Bytes(), want) {
		t.Fatalf("znnd license output differs from root LICENSE:\ngot:\n%s\nwant:\n%s", out.String(), string(want))
	}
}

func TestExplicitOnlyFlagOverlayPreservesConfigJSON(t *testing.T) {
	dir := t.TempDir()
	cfgPath := filepath.Join(dir, "config.json")
	raw := fmt.Sprintf(`{
		"DataPath": %q,
		"Name": "from-json",
		"LogLevel": "warn",
		"RPC": {
			"EnableHTTP": false,
			"HTTPPort": 40001,
			"EnableWS": false,
			"WSPort": 40002
		},
		"Net": {
			"ListenPort": 40003,
			"MaxPeers": 42,
			"MaxPendingPeers": 7
		}
	}`, dir)
	if err := os.WriteFile(cfgPath, []byte(raw), 0o600); err != nil {
		t.Fatalf("WriteFile: %v", err)
	}

	// Pass ONLY --config and --name; EnableHTTP/EnableWS/ports/MaxPeers from config.json MUST NOT be clobbered!
	var stderr bytes.Buffer
	cfg, _, _, err := buildConfigFromArgs([]string{"--config", cfgPath, "--name", "cli-override"}, &stderr)
	if err != nil {
		t.Fatalf("buildConfigFromArgs: %v", err)
	}
	if cfg.Name != "cli-override" {
		t.Fatalf("Name=%q, want cli-override", cfg.Name)
	}
	if cfg.LogLevel != "warn" {
		t.Fatalf("LogLevel=%q, want warn (from json)", cfg.LogLevel)
	}
	if cfg.RPC.EnableHTTP || cfg.RPC.EnableWS {
		t.Fatalf("unspecified --http/--ws flags clobbered config.json EnableHTTP=%v EnableWS=%v", cfg.RPC.EnableHTTP, cfg.RPC.EnableWS)
	}
	if cfg.RPC.HTTPPort != 40001 || cfg.RPC.WSPort != 40002 || cfg.Net.ListenPort != 40003 || cfg.Net.MaxPeers != 42 || cfg.Net.MaxPendingPeers != 7 {
		t.Fatalf("unspecified numeric flags clobbered config.json: rpc=%+v net=%+v", cfg.RPC, cfg.Net)
	}

	// Now explicitly override --http=true, --http-port=41111, --ws=true, --ws-port=41112, --loglevel=debug.
	cfg2, _, _, err := buildConfigFromArgs([]string{
		"--config", cfgPath,
		"--http=true", "--http-addr", "127.0.0.1", "--http-port", "41111",
		"--ws=true", "--ws-addr", "127.0.0.1", "--ws-port", "41112",
		"--host", "127.0.0.1", "--port", "41113",
		"--max-peers", "99", "--max-pending-peers", "12",
		"--loglevel", "debug",
	}, &stderr)
	if err != nil {
		t.Fatalf("buildConfigFromArgs override: %v", err)
	}
	if !cfg2.RPC.EnableHTTP || cfg2.RPC.HTTPPort != 41111 || !cfg2.RPC.EnableWS || cfg2.RPC.WSPort != 41112 ||
		cfg2.Net.ListenHost != "127.0.0.1" || cfg2.Net.ListenPort != 41113 ||
		cfg2.Net.MaxPeers != 99 || cfg2.Net.MaxPendingPeers != 12 || cfg2.LogLevel != "debug" {
		t.Fatalf("explicit overrides not applied: %+v", cfg2)
	}

	// Verify --loglevel trace is accepted (P7-33).
	cfgTrace, _, _, err := buildConfigFromArgs([]string{"--config", cfgPath, "--loglevel", "trace"}, &stderr)
	if err != nil {
		t.Fatalf("buildConfigFromArgs --loglevel trace: %v", err)
	}
	if cfgTrace.LogLevel != "trace" {
		t.Fatalf("LogLevel=%q, want trace", cfgTrace.LogLevel)
	}

	// Verify --plasma-profile flag is parsed and invalid profiles are rejected.
	cfgFlat, _, _, err := buildConfigFromArgs([]string{"--config", cfgPath, "--plasma-profile", "flat"}, &stderr)
	if err != nil {
		t.Fatalf("buildConfigFromArgs --plasma-profile flat: %v", err)
	}
	if cfgFlat.PlasmaProfile != "flat" {
		t.Fatalf("PlasmaProfile=%q, want flat", cfgFlat.PlasmaProfile)
	}
	if _, _, _, err := buildConfigFromArgs([]string{"--config", cfgPath, "--plasma-profile", "bogus"}, &stderr); err == nil {
		t.Fatal("expected error for invalid --plasma-profile bogus")
	}
}

func TestDataFlagReanchorsDefaultWalletPathWithConfigJSON(t *testing.T) {
	oldDir := t.TempDir()
	newDir := t.TempDir()
	customWallet := filepath.Join(t.TempDir(), "custom-wallet")
	cliWallet := filepath.Join(t.TempDir(), "cli-wallet")

	// Case 1: config.json sets DataPath (omits WalletPath) + CLI --data <newDir>
	// MUST re-anchor WalletPath to <newDir>/wallet!
	cfgDefaultWallet := filepath.Join(oldDir, "config-default-wallet.json")
	raw1 := fmt.Sprintf(`{"DataPath": %q, "LogLevel": "warn"}`, oldDir)
	if err := os.WriteFile(cfgDefaultWallet, []byte(raw1), 0o600); err != nil {
		t.Fatalf("WriteFile raw1: %v", err)
	}

	var stderr bytes.Buffer
	cfg1, _, _, err := buildConfigFromArgs([]string{"--config", cfgDefaultWallet, "--data", newDir}, &stderr)
	if err != nil {
		t.Fatalf("buildConfigFromArgs case 1: %v", err)
	}
	if cfg1.DataPath != newDir {
		t.Fatalf("case 1 DataPath=%q, want %q", cfg1.DataPath, newDir)
	}
	if wantW := filepath.Join(newDir, "wallet"); cfg1.WalletPath != wantW {
		t.Fatalf("case 1 WalletPath=%q, want %q", cfg1.WalletPath, wantW)
	}

	// Case 2: config.json sets explicit WalletPath + CLI --data <newDir>
	// MUST preserve explicit WalletPath from config.json!
	cfgExplicitWallet := filepath.Join(oldDir, "config-explicit-wallet.json")
	raw2 := fmt.Sprintf(`{"DataPath": %q, "WalletPath": %q}`, oldDir, customWallet)
	if err := os.WriteFile(cfgExplicitWallet, []byte(raw2), 0o600); err != nil {
		t.Fatalf("WriteFile raw2: %v", err)
	}
	cfg2, _, _, err := buildConfigFromArgs([]string{"--config", cfgExplicitWallet, "--data", newDir}, &stderr)
	if err != nil {
		t.Fatalf("buildConfigFromArgs case 2: %v", err)
	}
	if cfg2.DataPath != newDir {
		t.Fatalf("case 2 DataPath=%q, want %q", cfg2.DataPath, newDir)
	}
	if cfg2.WalletPath != customWallet {
		t.Fatalf("case 2 WalletPath=%q, want preserved %q", cfg2.WalletPath, customWallet)
	}

	// Case 3: CLI --data + --wallet overrides both.
	cfg3, _, _, err := buildConfigFromArgs([]string{"--config", cfgExplicitWallet, "--data", newDir, "--wallet", cliWallet}, &stderr)
	if err != nil {
		t.Fatalf("buildConfigFromArgs case 3: %v", err)
	}
	if cfg3.DataPath != newDir || cfg3.WalletPath != cliWallet {
		t.Fatalf("case 3 DataPath=%q WalletPath=%q, want (%q, %q)", cfg3.DataPath, cfg3.WalletPath, newDir, cliWallet)
	}
}

func TestExitCode2OnCanonicalStateUncertain(t *testing.T) {
	if rc := exitCodeForError(fmt.Errorf("wrapped: %w", chain.ErrCanonicalStateUncertain)); rc != 2 {
		t.Fatalf("exitCodeForError(ErrCanonicalStateUncertain) = %d, want 2", rc)
	}
	if rc := exitCodeForError(fmt.Errorf("wrapped: %w", chain.ErrUnknownActiveSpork)); rc != 2 {
		t.Fatalf("exitCodeForError(ErrUnknownActiveSpork) = %d, want 2", rc)
	}
	if rc := exitCodeForError(fmt.Errorf("normal error")); rc != 1 {
		t.Fatalf("exitCodeForError(normal) = %d, want 1", rc)
	}
	if rc := exitCodeForError(nil); rc != 0 {
		t.Fatalf("exitCodeForError(nil) = %d, want 0", rc)
	}
}

func TestPprofHostGuardRejectsDNSRebinding(t *testing.T) {
	h := pprofHostGuard(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		w.WriteHeader(http.StatusOK)
	}))

	for _, host := range []string{"localhost:6060", "127.0.0.1:6060", "[::1]:6060", "127.0.0.1"} {
		req := httptest.NewRequest(http.MethodGet, "http://127.0.0.1:6060/debug/pprof/", nil)
		req.Host = host
		rr := httptest.NewRecorder()
		h.ServeHTTP(rr, req)
		if rr.Code != http.StatusOK {
			t.Fatalf("host %q rejected with %d, want 200", host, rr.Code)
		}
	}

	for _, badHost := range []string{"evil.example:6060", "rebind.attacker.org", "localhost.evil.com:6060"} {
		req := httptest.NewRequest(http.MethodGet, "http://127.0.0.1:6060/debug/pprof/", nil)
		req.Host = badHost
		rr := httptest.NewRecorder()
		h.ServeHTTP(rr, req)
		if rr.Code != http.StatusForbidden {
			t.Fatalf("bad host %q returned %d, want 403", badHost, rr.Code)
		}
	}
}

func TestPermissiveConfigPasswordWarning(t *testing.T) {
	if runtime.GOOS == "windows" {
		t.Skip("POSIX permission bits not applicable on Windows")
	}
	dir := t.TempDir()
	cfgPath := filepath.Join(dir, "config.json")
	// Missing explicit GenesisFile so run exits quickly after config check, while still exercising the permission warning.
	cfgRaw := fmt.Sprintf(`{
		"DataPath": %q,
		"GenesisFile": %q,
		"LogLevel": "error",
		"Producer": {
			"Address": "z1qqjnwjjpnue8xmmpanz6csze6tcmtzzdtfsww7",
			"Index": 0,
			"KeyFilePath": %q,
			"Password": "secret-password"
		},
		"RPC": {"EnableHTTP": false, "EnableWS": false}
	}`, dir, filepath.Join(dir, "missing-genesis.json"), filepath.Join(dir, "missing-keyfile.json"))
	if err := os.WriteFile(cfgPath, []byte(cfgRaw), 0o644); err != nil {
		t.Fatalf("WriteFile: %v", err)
	}
	_ = os.Chmod(cfgPath, 0o644)

	var stdout, stderr bytes.Buffer
	_ = run(context.Background(), []string{"--config", cfgPath}, &stdout, &stderr)
	if !strings.Contains(stderr.String(), "warning: config file") {
		t.Fatalf("expected permissive config mode warning in stderr, got %q", stderr.String())
	}
}

func TestRunGracefulStartAndShutdownWithPprof(t *testing.T) {
	dir := t.TempDir()
	p1 := node.NewDeterministicKeyPair(0x01)
	sporkKP := node.NewDeterministicKeyPair(0x02)
	genCfg, err := node.BuildTestGenesis(999, 1_700_000_000, []*wallet.KeyPair{p1}, sporkKP, nil, nil)
	if err != nil {
		t.Fatalf("BuildTestGenesis: %v", err)
	}
	genRaw, err := node.MarshalGenesisJSON(genCfg)
	if err != nil {
		t.Fatalf("MarshalGenesisJSON: %v", err)
	}
	genPath := filepath.Join(dir, "genesis.json")
	if err := os.WriteFile(genPath, genRaw, 0o600); err != nil {
		t.Fatalf("WriteFile genesis: %v", err)
	}

	cfgPath := filepath.Join(dir, "config.json")
	cfgRaw := fmt.Sprintf(`{
		"DataPath": %q,
		"GenesisFile": %q,
		"LogLevel": "error",
		"SharedCacheBytes": 4194304,
		"HotCacheBytes": 2097152,
		"RPC": {"EnableHTTP": true, "HTTPHost": "127.0.0.1", "HTTPPort": 0, "EnableWS": false},
		"Net": {"ListenHost": "127.0.0.1", "ListenPort": 0, "Seeders": [], "PeerstoreDir": ""}
	}`, dir, genPath)
	if err := os.WriteFile(cfgPath, []byte(cfgRaw), 0o600); err != nil {
		t.Fatalf("WriteFile config: %v", err)
	}

	ctx, cancel := context.WithTimeout(context.Background(), 600*time.Millisecond)
	defer cancel()

	var stdout, stderr bytes.Buffer
	rc := run(ctx, []string{"--config", cfgPath, "--pprof", "--pprof.addr", "127.0.0.1", "--pprof.port", "0"}, &stdout, &stderr)
	if rc != 0 {
		t.Fatalf("run returned rc=%d, stderr=%s", rc, stderr.String())
	}
	if !strings.Contains(stderr.String(), "pprof listening on") {
		t.Fatalf("expected pprof startup line in stderr, got %q", stderr.String())
	}
}

func TestSignalHandlerGracefulThenForceQuitOnSecondSignal(t *testing.T) {
	// 1. Clean shutdown without signals exits cleanly with no forceExit call.
	t.Run("cleanup_without_signal", func(t *testing.T) {
		sigCh := make(chan os.Signal, 2)
		forceCh := make(chan int, 1)
		var stderr bytes.Buffer
		ctx, cleanup := setupSignalHandler(context.Background(), sigCh, &stderr, func(code int) {
			forceCh <- code
		})
		cleanup()
		cleanup() // idempotent
		if ctx.Err() == nil {
			t.Fatalf("expected ctx cancelled after cleanup")
		}
		select {
		case code := <-forceCh:
			t.Fatalf("unexpected forceExit(%d) on normal cleanup", code)
		default:
		}
	})

	// 2. First signal cancels ctx for graceful shutdown; second signal force-quits with exit code 1 (P7-21).
	t.Run("second_signal_forces_exit_1", func(t *testing.T) {
		sigCh := make(chan os.Signal, 2)
		forceCh := make(chan int, 1)
		var stderr bytes.Buffer
		ctx, cleanup := setupSignalHandler(context.Background(), sigCh, &stderr, func(code int) {
			forceCh <- code
		})
		defer cleanup()

		// Send first SIGINT -> must cancel ctx without calling forceExit.
		sigCh <- syscall.SIGINT
		select {
		case <-ctx.Done():
		case <-time.After(time.Second):
			t.Fatalf("first signal did not cancel context")
		}
		select {
		case code := <-forceCh:
			t.Fatalf("first signal must not forceExit, got %d", code)
		case <-time.After(30 * time.Millisecond):
		}

		// Send second SIGTERM while graceful shutdown is still running -> must invoke forceExit(1)!
		sigCh <- syscall.SIGTERM
		select {
		case code := <-forceCh:
			if code != 1 {
				t.Fatalf("second signal forceExit code = %d, want 1", code)
			}
		case <-time.After(time.Second):
			t.Fatalf("second signal did not trigger immediate forceExit")
		}
	})
}

func TestRollbackSubcommandCLI(t *testing.T) {
	// 1. CLI argument validation cases.
	for _, tc := range []struct {
		name    string
		args    []string
		wantErr string
	}{
		{"missing_target", []string{"rollback"}, "either --height or --blocks is required"},
		{"mutually_exclusive", []string{"rollback", "--height", "5", "--blocks", "2"}, "mutually exclusive"},
		{"height_zero", []string{"rollback", "--height", "0"}, "--height must be >= 1"},
		{"blocks_zero", []string{"rollback", "--blocks", "0"}, "--blocks must be > 0"},
		{"chunk_zero", []string{"rollback", "--height", "1", "--chunk-size", "0"}, "--chunk-size must be > 0"},
		{"chunk_too_large", []string{"rollback", "--height", "1", "--chunk-size", "999999"}, "exceeds maximum"},
		{"extra_positional", []string{"rollback", "10"}, "unexpected positional argument"},
		{"duplicate_data", []string{"--data", "/tmp/a", "rollback", "--data", "/tmp/b", "--height", "1"}, "--data specified both before and after rollback"},
		{"duplicate_config", []string{"--config", "/tmp/a.json", "rollback", "--config", "/tmp/b.json", "--height", "1"}, "--config specified both before and after rollback"},
		{"empty_data_after", []string{"rollback", "--data", "", "--height", "1"}, "--data must not be empty"},
		{"empty_data_before", []string{"--data", "", "rollback", "--height", "1"}, "--data must not be empty"},
		{"empty_data_whitespace", []string{"rollback", "--data", "   ", "--height", "1"}, "--data must not be empty"},
		{"empty_config_after", []string{"rollback", "--config", "", "--height", "1"}, "--config must not be empty"},
		{"empty_config_before", []string{"--config", "", "rollback", "--height", "1"}, "--config must not be empty"},
		{"inapplicable_global_flag", []string{"--pprof", "rollback", "--height", "1"}, "not applicable to rollback"},
	} {
		t.Run("validation/"+tc.name, func(t *testing.T) {
			var out, errBuf bytes.Buffer
			rc := run(context.Background(), tc.args, &out, &errBuf)
			if rc != 1 {
				t.Fatalf("args=%v: rc=%d, want 1 (stdout=%q stderr=%q)", tc.args, rc, out.String(), errBuf.String())
			}
			if out.Len() != 0 {
				t.Fatalf("args=%v: expected empty stdout, got %q", tc.args, out.String())
			}
			if !strings.Contains(errBuf.String(), tc.wantErr) {
				t.Fatalf("args=%v: stderr %q missing %q", tc.args, errBuf.String(), tc.wantErr)
			}
			var buildErr bytes.Buffer
			if _, _, _, err := buildConfigFromArgs(tc.args, &buildErr); err == nil {
				t.Fatalf("buildConfigFromArgs(%v): expected error", tc.args)
			}
		})
	}

	// 2. End-to-end CLI rollback against a real multi-momentum node data directory.
	dir := t.TempDir()
	p1 := node.NewDeterministicKeyPair(0x71)
	sporkKP := node.NewDeterministicKeyPair(0x72)
	genesisTs := int64(1_700_000_000)
	genCfg, err := node.BuildTestGenesis(991, genesisTs, []*wallet.KeyPair{p1}, sporkKP, nil, nil)
	if err != nil {
		t.Fatalf("BuildTestGenesis: %v", err)
	}

	clk := common.NewMockClock(time.Unix(genesisTs, 0).UTC())
	mn, err := node.NewMockNode(context.Background(), node.MockNodeOptions{
		Name:          "cli-rollback-node",
		DataPath:      dir,
		GenesisConfig: genCfg,
		ProducerKey:   p1,
		Clock:         clk,
		DisableP2P:    true,
	})
	if err != nil {
		t.Fatalf("NewMockNode: %v", err)
	}

	slotTs := uint64(genesisTs)
	for h := uint64(2); h <= 8; h++ {
		slotTs += 10
		clk.Set(time.Unix(int64(slotTs)+1, 0).UTC())
		if _, err := mn.ProduceSlotAt(context.Background(), slotTs); err != nil {
			_ = mn.Stop()
			t.Fatalf("ProduceSlotAt(%d): %v", h, err)
		}
	}

	// While node is running, CLI rollback must fail with ErrDataDirLocked.
	{
		var out, errBuf bytes.Buffer
		rc := run(context.Background(), []string{"rollback", "--data", dir, "--height", "4"}, &out, &errBuf)
		if rc != 1 || !strings.Contains(errBuf.String(), "locked") {
			_ = mn.Stop()
			t.Fatalf("expected locked error while running: rc=%d stderr=%q", rc, errBuf.String())
		}
	}
	if err := mn.Stop(); err != nil {
		t.Fatalf("Stop: %v", err)
	}

	// Write config.json pointing to dir and test --config before rollback + --dry-run.
	cfgPath := filepath.Join(dir, "config.json")
	cfgRaw := fmt.Sprintf(`{"DataPath": %q, "SharedCacheBytes": 4194304, "RPC": {"EnableHTTP": false, "EnableWS": false}}`, dir)
	if err := os.WriteFile(cfgPath, []byte(cfgRaw), 0o600); err != nil {
		t.Fatalf("WriteFile config: %v", err)
	}

	{
		var out, errBuf bytes.Buffer
		rc := run(context.Background(), []string{"--config", cfgPath, "rollback", "--height", "4", "--dry-run"}, &out, &errBuf)
		if rc != 0 {
			t.Fatalf("dry-run rc=%d stderr=%q", rc, errBuf.String())
		}
		if !strings.Contains(out.String(), "dry-run: no databases were modified") ||
			!strings.Contains(out.String(), "rollback:  4 momentum(s)") {
			t.Fatalf("unexpected dry-run stdout: %q", out.String())
		}
	}

	// Verify --dry-run --compact shows planned compaction both when rolling back and at current height.
	{
		var out, errBuf bytes.Buffer
		rc := run(context.Background(), []string{"--config", cfgPath, "rollback", "--height", "8", "--compact", "--dry-run"}, &out, &errBuf)
		if rc != 0 {
			t.Fatalf("at-height compact dry-run rc=%d stderr=%q", rc, errBuf.String())
		}
		if !strings.Contains(out.String(), "compact:   nom, cache, consensus (planned synchronous compaction)") {
			t.Fatalf("expected planned compaction in at-height dry-run stdout, got %q", out.String())
		}
	}
	{
		var out, errBuf bytes.Buffer
		rc := run(context.Background(), []string{"rollback", "--help"}, &out, &errBuf)
		if rc != 0 || !strings.Contains(out.String(), "backfill a behind cache") || !strings.Contains(out.String(), "resume with --height") {
			t.Fatalf("unexpected rollback --help output: rc=%d stdout=%q", rc, out.String())
		}
	}

	// Execute real rollback with --data BEFORE rollback and --blocks 4 (8 -> 4), --chunk-size 2, --compact.
	{
		var out, errBuf bytes.Buffer
		rc := run(context.Background(), []string{"--data", dir, "rollback", "--blocks", "4", "--chunk-size", "2", "--compact"}, &out, &errBuf)
		if rc != 0 {
			t.Fatalf("rollback rc=%d stderr=%q", rc, errBuf.String())
		}
		if !strings.Contains(out.String(), "rollback complete") ||
			!strings.Contains(out.String(), "to:        height 4 ") ||
			!strings.Contains(out.String(), "removed:   4 momentum(s) in 2 batch(es)") ||
			!strings.Contains(out.String(), "compacted: true") {
			t.Fatalf("unexpected rollback stdout: %q", out.String())
		}
	}

	// Re-running --height 4 reports clean no-op with exit 0.
	{
		var out, errBuf bytes.Buffer
		rc := run(context.Background(), []string{"rollback", "--data", dir, "--height", "4"}, &out, &errBuf)
		if rc != 0 || !strings.Contains(out.String(), "already at height 4") {
			t.Fatalf("no-op rc=%d stdout=%q stderr=%q", rc, out.String(), errBuf.String())
		}
	}

	// Verify MockNode restarts cleanly at height 4.
	mn2, err := node.NewMockNode(context.Background(), node.MockNodeOptions{
		Name:       "post-cli-rollback",
		DataPath:   dir,
		DisableP2P: true,
	})
	if err != nil {
		t.Fatalf("restart after CLI rollback: %v", err)
	}
	defer func() { _ = mn2.Stop() }()
	if mn2.MomentumPool().Height() != 4 {
		t.Fatalf("height after CLI rollback = %d, want 4", mn2.MomentumPool().Height())
	}

	// 3. Regression: empty --data "" (e.g., --data "$UNSET_VAR") MUST fail and NEVER
	//    fall back to DefaultDataPath() under HOME!
	t.Run("empty_data_never_touches_default_home_chain", func(t *testing.T) {
		fakeHome := t.TempDir()
		t.Setenv("HOME", fakeHome)
		if runtime.GOOS == "windows" {
			t.Setenv("LOCALAPPDATA", fakeHome)
		}
		defDir := node.DefaultDataPath()
		mnDef, err := node.NewMockNode(context.Background(), node.MockNodeOptions{
			Name:          "default-home-node",
			DataPath:      defDir,
			GenesisConfig: genCfg,
			ProducerKey:   p1,
			Clock:         common.NewMockClock(time.Unix(genesisTs, 0).UTC()),
			DisableP2P:    true,
		})
		if err != nil {
			t.Fatalf("NewMockNode default home: %v", err)
		}
		clkDef := mnDef.Clock.(*common.MockClock)
		for h := uint64(2); h <= 4; h++ {
			ts := uint64(genesisTs) + (h-1)*10
			clkDef.Set(time.Unix(int64(ts)+1, 0).UTC())
			if _, err := mnDef.ProduceSlotAt(context.Background(), ts); err != nil {
				_ = mnDef.Stop()
				t.Fatalf("ProduceSlotAt(%d): %v", h, err)
			}
		}
		if err := mnDef.Stop(); err != nil {
			t.Fatalf("Stop default home node: %v", err)
		}

		for _, args := range [][]string{
			{"rollback", "--data", "", "--height", "1"},
			{"--data", "", "rollback", "--height", "1"},
		} {
			var out, errBuf bytes.Buffer
			if rc := run(context.Background(), args, &out, &errBuf); rc != 1 {
				t.Fatalf("args=%v: rc=%d, want 1 (stdout=%q stderr=%q)", args, rc, out.String(), errBuf.String())
			}
		}

		// Verify default home chain is STILL untouched at height 4!
		checkRes, err := node.Rollback(context.Background(), &node.Config{DataPath: defDir}, node.RollbackOptions{
			TargetHeight: 4,
			DryRun:       true,
		})
		if err != nil {
			t.Fatalf("verify default home chain: %v", err)
		}
		if checkRes.FromHeight != 4 {
			t.Fatalf("default home chain height changed to %d, want 4", checkRes.FromHeight)
		}
	})

	// 4. Regression: ErrCanonicalStateUncertain must exit 2 and MUST NOT recommend a same-height retry.
	t.Run("uncertain_canonical_state_exits_2_without_retry_advice", func(t *testing.T) {
		corruptDir := t.TempDir()
		mnC, err := node.NewMockNode(context.Background(), node.MockNodeOptions{
			Name:          "uncertain-cli-node",
			DataPath:      corruptDir,
			GenesisConfig: genCfg,
			ProducerKey:   p1,
			Clock:         common.NewMockClock(time.Unix(genesisTs, 0).UTC()),
			DisableP2P:    true,
		})
		if err != nil {
			t.Fatalf("NewMockNode: %v", err)
		}
		clkC := mnC.Clock.(*common.MockClock)
		ts := uint64(genesisTs) + 10
		clkC.Set(time.Unix(int64(ts)+1, 0).UTC())
		if _, err := mnC.ProduceSlotAt(context.Background(), ts); err != nil {
			_ = mnC.Stop()
			t.Fatalf("ProduceSlotAt: %v", err)
		}
		h1Hash := mnC.GenesisHash()
		if err := mnC.Stop(); err != nil {
			t.Fatalf("Stop: %v", err)
		}

		// Corrupt logical application frontier [0x55, 0x00] to height 1 while metadata stays at height 2.
		nomDB, err := pebble.Open(filepath.Join(corruptDir, "nom"), pebble.DefaultConfig(nil))
		if err != nil {
			t.Fatalf("open nom DB: %v", err)
		}
		b := nomDB.NewBatch()
		if err := b.Set([]byte{storage.PrefixFrontier, chain.KeyFrontierIdentifier},
			nom.SerializeHashHeightProto(types.HashHeight{Hash: h1Hash, Height: 1})); err != nil {
			t.Fatalf("Set corrupted frontier: %v", err)
		}
		if err := b.Commit(true); err != nil {
			t.Fatalf("Commit: %v", err)
		}
		_ = b.Close()
		_ = nomDB.Close()

		var out, errBuf bytes.Buffer
		rc := run(context.Background(), []string{"rollback", "--data", corruptDir, "--height", "2"}, &out, &errBuf)
		if rc != 2 {
			t.Fatalf("uncertain canonical state rc = %d, want 2 (stderr=%q)", rc, errBuf.String())
		}
		if !strings.Contains(errBuf.String(), "canonical state is uncertain") {
			t.Fatalf("expected uncertain state error message, got %q", errBuf.String())
		}
		if strings.Contains(errBuf.String(), "re-run with --height") {
			t.Fatalf("must not recommend same-height retry on uncertain canonical state: %q", errBuf.String())
		}
	})
}
