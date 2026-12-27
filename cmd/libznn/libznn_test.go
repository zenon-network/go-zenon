package main

import (
	"bytes"
	"context"
	"errors"
	"fmt"
	"net/http"
	"os"
	"path/filepath"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/zenon-network/go-zenon-v1/internal/chain"
	"github.com/zenon-network/go-zenon-v1/internal/genesis"
	"github.com/zenon-network/go-zenon-v1/internal/node"
	"github.com/zenon-network/go-zenon-v1/internal/pillar"
	"github.com/zenon-network/go-zenon-v1/internal/types"
	"github.com/zenon-network/go-zenon-v1/internal/wallet"
)

type syncBuffer struct {
	mu  sync.Mutex
	buf bytes.Buffer
}

func (b *syncBuffer) Write(p []byte) (int, error) {
	b.mu.Lock()
	defer b.mu.Unlock()
	return b.buf.Write(p)
}

func (b *syncBuffer) String() string {
	b.mu.Lock()
	defer b.mu.Unlock()
	return b.buf.String()
}

func (b *syncBuffer) Reset() {
	b.mu.Lock()
	defer b.mu.Unlock()
	b.buf.Reset()
}

func TestControllerRejectsEmptyBadJSONAndDoubleStart(t *testing.T) {
	var stdout, stderr bytes.Buffer
	ctrl := newController(&stdout, &stderr)

	// Safe idempotent no-op when stopped (prints nothing).
	ctrl.Stop()
	if stdout.Len() != 0 {
		t.Fatalf("Stop on stopped node should be a silent no-op, got %q", stdout.String())
	}

	// Empty and malformed JSON return 1 without panicking.
	if rc := ctrl.RunWithConfigJSON(""); rc != 1 {
		t.Fatalf("empty JSON rc=%d, want 1", rc)
	}
	if rc := ctrl.RunWithConfigJSON("   "); rc != 1 {
		t.Fatalf("whitespace JSON rc=%d, want 1", rc)
	}
	if rc := ctrl.RunWithConfigJSON("{not-json"); rc != 1 {
		t.Fatalf("malformed JSON rc=%d, want 1", rc)
	}
	// Genuinely invalid config (HTTPPort < 0) in isolated TempDir with Seeders=[] returns 1.
	badDir := t.TempDir()
	badCfgJSON := fmt.Sprintf(`{"DataPath": %q, "RPC": {"HTTPPort": -1}, "Net": {"Seeders": [], "PeerstoreDir": ""}}`, badDir)
	if rc := ctrl.RunWithConfigJSON(badCfgJSON); rc != 1 {
		t.Fatalf("invalid config (HTTPPort=-1) rc=%d, want 1", rc)
	}
	if ctrl.IsRunning() {
		t.Fatalf("controller should not be running after failed starts")
	}

	// Prepare a valid genesis + config JSON and start cleanly.
	dir := t.TempDir()
	p1 := node.NewDeterministicKeyPair(0x01)
	sporkKP := node.NewDeterministicKeyPair(0x02)
	genCfg, err := node.BuildTestGenesis(555, 1_700_000_000, []*wallet.KeyPair{p1}, sporkKP, nil, nil)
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

	cfgJSON := fmt.Sprintf(`{
		"DataPath": %q,
		"GenesisFile": %q,
		"LogLevel": "error",
		"RPC": {"EnableHTTP": true, "HTTPHost": "127.0.0.1", "HTTPPort": 0, "EnableWS": false},
		"Net": {"ListenHost": "127.0.0.1", "ListenPort": 0, "Seeders": [], "PeerstoreDir": ""}
	}`, dir, genPath)

	// Start returns 0 non-blockingly.
	if rc := ctrl.RunWithConfigJSON(cfgJSON); rc != 0 {
		t.Fatalf("valid RunWithConfigJSON rc=%d, want 0 (stderr=%s)", rc, stderr.String())
	}
	if !ctrl.IsRunning() {
		t.Fatalf("expected controller running after rc=0")
	}

	// Already-running returns 1 cleanly without crashing or stopping the active node.
	if rc := ctrl.RunWithConfigJSON(cfgJSON); rc != 1 {
		ctrl.Stop()
		t.Fatalf("double start rc=%d, want 1", rc)
	}

	// Stop blocks until teardown completes and prints exact StoppedBanner.
	stdout.Reset()
	ctrl.Stop()
	if ctrl.IsRunning() {
		t.Fatalf("expected controller stopped")
	}
	if stdout.String() != StoppedBanner {
		t.Fatalf("Stop stdout = %q, want %q", stdout.String(), StoppedBanner)
	}

	// Unknown LogLevel ("invalid-level") defaults gracefully to "info" (P7-39 / P7-42)
	// and starts/stops cleanly in an isolated TempDir without touching $HOME or public seeders.
	unknownLogDir := t.TempDir()
	unknownLogCfgJSON := fmt.Sprintf(`{
		"DataPath": %q,
		"GenesisFile": %q,
		"LogLevel": "invalid-level",
		"RPC": {"EnableHTTP": true, "HTTPHost": "127.0.0.1", "HTTPPort": 0, "EnableWS": false},
		"Net": {"ListenHost": "127.0.0.1", "ListenPort": 0, "Seeders": [], "PeerstoreDir": ""}
	}`, unknownLogDir, genPath)
	stderr.Reset()
	if rc := ctrl.RunWithConfigJSON(unknownLogCfgJSON); rc != 0 {
		t.Fatalf("unknown LogLevel RunWithConfigJSON rc=%d, want 0 (stderr=%s)", rc, stderr.String())
	}
	if !ctrl.IsRunning() {
		t.Fatalf("expected controller running for unknown LogLevel fallback")
	}
	ctrl.Stop()
	if ctrl.IsRunning() {
		t.Fatalf("expected controller stopped after unknown LogLevel test")
	}

	// Second Stop is an idempotent no-op (does not print banner again).
	stdout.Reset()
	ctrl.Stop()
	if stdout.Len() != 0 {
		t.Fatalf("second Stop should be silent no-op, got %q", stdout.String())
	}
}

func TestControllerConcurrentStopAndRestartSerialization(t *testing.T) {
	var stdout, stderr syncBuffer
	ctrl := newController(&stdout, &stderr)

	dir := t.TempDir()
	p1 := node.NewDeterministicKeyPair(0x11)
	sporkKP := node.NewDeterministicKeyPair(0x12)
	genCfg, err := node.BuildTestGenesis(556, 1_700_000_000, []*wallet.KeyPair{p1}, sporkKP, nil, nil)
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

	cfgJSON := fmt.Sprintf(`{
		"DataPath": %q,
		"GenesisFile": %q,
		"LogLevel": "error",
		"RPC": {"EnableHTTP": true, "HTTPHost": "127.0.0.1", "HTTPPort": 0, "EnableWS": false},
		"Net": {"ListenHost": "127.0.0.1", "ListenPort": 0, "Seeders": [], "PeerstoreDir": ""}
	}`, dir, genPath)

	// Phase 1: 4 concurrent Stop() calls must serialize behind full teardown and
	// print StoppedBanner exactly once; no caller may observe IsRunning()==true on return.
	if rc := ctrl.RunWithConfigJSON(cfgJSON); rc != 0 {
		t.Fatalf("start 1 rc=%d (stderr=%s)", rc, stderr.String())
	}
	stdout.Reset()

	var wg sync.WaitGroup
	startGate := make(chan struct{})
	runningAfterStop := make(chan bool, 4)
	for i := 0; i < 4; i++ {
		wg.Add(1)
		go func() {
			defer wg.Done()
			<-startGate
			ctrl.Stop()
			runningAfterStop <- ctrl.IsRunning()
		}()
	}
	close(startGate)
	wg.Wait()
	close(runningAfterStop)

	for stillRunning := range runningAfterStop {
		if stillRunning {
			t.Fatalf("concurrent Stop() returned before teardown completed")
		}
	}
	if count := strings.Count(stdout.String(), StoppedBanner); count != 1 {
		t.Fatalf("expected StoppedBanner printed once, got %d (%q)", count, stdout.String())
	}

	// Phase 2: Concurrent Stop() + immediate restart RunWithConfigJSON() on the
	// SAME DataPath must serialize cleanly without colliding on .lock or listeners.
	if rc := ctrl.RunWithConfigJSON(cfgJSON); rc != 0 {
		t.Fatalf("start 2 rc=%d (stderr=%s)", rc, stderr.String())
	}
	stdout.Reset()
	stderr.Reset()

	stopStarted := make(chan struct{})
	stopDone := make(chan struct{})
	go func() {
		close(stopStarted)
		ctrl.Stop()
		close(stopDone)
	}()
	<-stopStarted

	// Hammer RunWithConfigJSON concurrently while Stop() is tearing down; as soon
	// as Stop() releases c.mu (after .lock release), restart MUST succeed with rc=0!
	restartDeadline := time.Now().Add(5 * time.Second)
	restarted := false
	for time.Now().Before(restartDeadline) {
		if rc := ctrl.RunWithConfigJSON(cfgJSON); rc == 0 {
			restarted = true
			break
		}
		time.Sleep(5 * time.Millisecond)
	}
	<-stopDone
	if !restarted {
		t.Fatalf("concurrent restart failed after Stop() (stderr=%s)", stderr.String())
	}
	if !ctrl.IsRunning() {
		t.Fatalf("expected controller running after clean restart")
	}

	// Final clean stop.
	ctrl.Stop()
	if ctrl.IsRunning() {
		t.Fatalf("expected controller stopped after final Stop()")
	}
}

func TestControllerStopsServingOnFatalError(t *testing.T) {
	var stdout, stderr syncBuffer
	ctrl := newController(&stdout, &stderr)

	dir := t.TempDir()
	walletDir := filepath.Join(dir, "wallet")
	if err := os.MkdirAll(walletDir, 0o700); err != nil {
		t.Fatalf("MkdirAll wallet: %v", err)
	}

	const testMnemonic = "abstract affair idle position alien fluid board ordinary exist afraid chapter wood wood guide sun walnut crew perfect place firm poverty model side million"
	const testPassword = "test-password"

	ks, err := wallet.NewKeyStoreFromMnemonic(testMnemonic)
	if err != nil {
		t.Fatalf("NewKeyStoreFromMnemonic: %v", err)
	}
	defer ks.Zeroize()

	prodKP, err := ks.DeriveForIndexPath(0)
	if err != nil {
		t.Fatalf("DeriveForIndexPath(0): %v", err)
	}
	defer prodKP.Zeroize()

	sporkKP, err := ks.DeriveForIndexPath(2)
	if err != nil {
		t.Fatalf("DeriveForIndexPath(2): %v", err)
	}
	defer sporkKP.Zeroize()

	// Encrypt the keyfile (Argon2, slow under -race) BEFORE sampling the genesis
	// time so that cost never eats into the slot windows below.
	kf, err := ks.EncryptAt(testPassword, time.Now().Unix())
	if err != nil {
		t.Fatalf("EncryptAt: %v", err)
	}
	kfPath := filepath.Join(walletDir, "producer.json")
	if err := kf.Write(kfPath); err != nil {
		t.Fatalf("Write keyfile: %v", err)
	}

	// Genesis 1s in the past: the node's own wall-clock slot scheduler can first
	// produce height 2 (and hit the fatal spork itself) only at genesisTs+10, so
	// node startup gets ~9s before it could race the explicit trigger below.
	const slotSec = 10 // LegacyDposV1 BlockTimeSec
	genesisTs := time.Now().Unix() - 1

	// Build a genesis that boots cleanly at height 1 but enforces an unknown spork
	// at height 2, triggering chain.ErrUnknownActiveSpork -> n.FatalDone() on height 2!
	genCfg, err := node.BuildTestGenesis(557, genesisTs, []*wallet.KeyPair{prodKP}, sporkKP, nil, nil)
	if err != nil {
		t.Fatalf("BuildTestGenesis: %v", err)
	}
	unknownSpork := types.Hash{0xfe, 0xed, 0xfa, 0xce, 0x01, 0x02, 0x03, 0x04}
	genCfg.SporkConfig.Sporks = append(genCfg.SporkConfig.Sporks, &genesis.SporkGenesisInfo{
		Id:                unknownSpork,
		Name:              "unknown-future-spork",
		Description:       "enforces at height 2 to exercise libznn fatal watcher",
		Activated:         true,
		EnforcementHeight: 2,
	})

	genRaw, err := node.MarshalGenesisJSON(genCfg)
	if err != nil {
		t.Fatalf("MarshalGenesisJSON: %v", err)
	}
	genPath := filepath.Join(dir, "genesis.json")
	if err := os.WriteFile(genPath, genRaw, 0o600); err != nil {
		t.Fatalf("WriteFile genesis: %v", err)
	}

	cfgJSON := fmt.Sprintf(`{
		"DataPath": %q,
		"WalletPath": %q,
		"GenesisFile": %q,
		"LogLevel": "error",
		"SharedCacheBytes": 4194304,
		"HotCacheBytes": 2097152,
		"Producer": {
			"Address": %q,
			"Index": 0,
			"KeyFilePath": %q,
			"Password": %q
		},
		"RPC": {"EnableHTTP": true, "HTTPHost": "127.0.0.1", "HTTPPort": 0, "EnableWS": false},
		"Net": {"ListenHost": "127.0.0.1", "ListenPort": 0, "MinPeers": 0, "MinConnectedPeers": 0, "Seeders": [], "PeerstoreDir": ""}
	}`, dir, walletDir, genPath, prodKP.Address.String(), kfPath, testPassword)

	if rc := ctrl.RunWithConfigJSON(cfgJSON); rc != 0 {
		t.Fatalf("RunWithConfigJSON rc=%d, want 0 (stderr=%s)", rc, stderr.String())
	}
	defer ctrl.Stop()

	n := ctrl.activeNode()
	if n == nil || n.PillarWorker() == nil || n.HTTPAddr() == "" {
		t.Fatalf("expected live node with PillarWorker and HTTPAddr")
	}
	httpURL := "http://" + n.HTTPAddr()

	// Confirm HTTP JSON-RPC is actively serving before the fatal error.
	rpcClient := &http.Client{Timeout: time.Second}
	rpcReq := `{"jsonrpc":"2.0","id":1,"method":"ledger.getFrontierMomentum","params":[]}`
	resp, err := rpcClient.Post(httpURL, "application/json", strings.NewReader(rpcReq))
	if err != nil {
		t.Fatalf("HTTP RPC before fatal error failed: %v", err)
	}
	_ = resp.Body.Close()
	if resp.StatusCode != http.StatusOK {
		t.Fatalf("HTTP RPC status = %d, want 200", resp.StatusCode)
	}

	// Trigger height 2 production -> ErrUnknownActiveSpork -> n.FatalDone()!
	// Sample the slot right before ProduceSlot (not before keyfile encryption and
	// node startup): the worker drops any momentum not ready by StartTime + 3s
	// (LUP-181), so the slot must not age during setup on a slow runner. Use the
	// earliest on-grid slot after genesis that starts no earlier than now: it is
	// on time (now <= StartTime), within MaxFutureTimestampSec (< 10s ahead),
	// and on-grid for the seal verifier.
	slotK := (time.Now().Unix() - genesisTs + slotSec - 1) / slotSec
	if slotK < 1 {
		slotK = 1
	}
	slotStart := time.Unix(genesisTs+slotK*slotSec, 0).UTC()
	_, prodErr := n.PillarWorker().ProduceSlot(context.Background(), pillar.SlotEvent{
		Producer:  prodKP.Address,
		StartTime: slotStart,
		EndTime:   slotStart.Add(10 * time.Second),
	})
	if !errors.Is(prodErr, chain.ErrUnknownActiveSpork) {
		t.Fatalf("ProduceSlot err = %v, want ErrUnknownActiveSpork", prodErr)
	}

	// Controller's FatalDone() watcher MUST automatically stop the node so libznn
	// never continues serving uncertain state (P7-21).
	deadline := time.Now().Add(5 * time.Second)
	for time.Now().Before(deadline) {
		if !ctrl.IsRunning() {
			break
		}
		time.Sleep(15 * time.Millisecond)
	}
	if ctrl.IsRunning() {
		t.Fatalf("Controller still running after FatalDone(); expected automatic stop")
	}

	// HTTP JSON-RPC listener MUST be closed and refuse requests now.
	if respAfter, errAfter := rpcClient.Post(httpURL, "application/json", strings.NewReader(rpcReq)); errAfter == nil {
		_ = respAfter.Body.Close()
		t.Fatalf("expected HTTP RPC to stop serving after fatal error, got status %d", respAfter.StatusCode)
	}
	if !strings.Contains(stderr.String(), "fatal runtime node error") {
		t.Fatalf("expected fatal runtime error log in stderr, got %q", stderr.String())
	}

	// Subsequent Stop() must be a safe silent no-op.
	stdout.Reset()
	ctrl.Stop()
	if stdout.String() != "" {
		t.Fatalf("Stop after fatal auto-stop should be a silent no-op, got %q", stdout.String())
	}
}

type panicOnceWriter struct {
	mu       sync.Mutex
	panicked bool
	matchSub string
	buf      bytes.Buffer
}

func (w *panicOnceWriter) Write(p []byte) (int, error) {
	w.mu.Lock()
	if !w.panicked && (w.matchSub == "" || strings.Contains(string(p), w.matchSub)) {
		w.panicked = true
		w.mu.Unlock()
		panic("injected writer panic")
	}
	defer w.mu.Unlock()
	return w.buf.Write(p)
}

func (w *panicOnceWriter) String() string {
	w.mu.Lock()
	defer w.mu.Unlock()
	return w.buf.String()
}

func TestControllerMutexNeverLeakedAfterRecoveredPanic(t *testing.T) {
	dir := t.TempDir()
	p1 := node.NewDeterministicKeyPair(0x21)
	sporkKP := node.NewDeterministicKeyPair(0x22)
	genCfg, err := node.BuildTestGenesis(558, 1_700_000_000, []*wallet.KeyPair{p1}, sporkKP, nil, nil)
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

	validCfgJSON := fmt.Sprintf(`{
		"DataPath": %q,
		"GenesisFile": %q,
		"LogLevel": "error",
		"SharedCacheBytes": 4194304,
		"HotCacheBytes": 2097152,
		"RPC": {"EnableHTTP": true, "HTTPHost": "127.0.0.1", "HTTPPort": 0, "EnableWS": false},
		"Net": {"ListenHost": "127.0.0.1", "ListenPort": 0, "Seeders": [], "PeerstoreDir": ""}
	}`, dir, genPath)

	// Subtest 1: Panic inside Stop() (while c.mu is held) MUST unlock c.mu,
	// clear c.active, stop watchTG outside c.mu, and allow subsequent Start+Stop
	// without deadlocking (P7-24).
	t.Run("panic_during_stop", func(t *testing.T) {
		panicStdout := &panicOnceWriter{matchSub: StoppedBanner}
		var stderr syncBuffer
		ctrl := newController(panicStdout, &stderr)

		if rc := ctrl.RunWithConfigJSON(validCfgJSON); rc != 0 {
			t.Fatalf("initial RunWithConfigJSON rc=%d, want 0 (stderr=%s)", rc, stderr.String())
		}

		// Trigger panic while writing StoppedBanner under c.mu inside Stop().
		ctrl.Stop()
		if !strings.Contains(stderr.String(), "recovered panic in StopNode") {
			t.Fatalf("expected recovered panic log in stderr, got %q", stderr.String())
		}

		// Subsequent IsRunning() and RunWithConfigJSON() MUST acquire c.mu promptly
		// (never deadlock) and start a fresh node cleanly on the same DataPath!
		done := make(chan int, 1)
		go func() {
			if ctrl.IsRunning() {
				done <- -1
				return
			}
			done <- ctrl.RunWithConfigJSON(validCfgJSON)
		}()

		select {
		case rc := <-done:
			if rc != 0 {
				ctrl.Stop()
				t.Fatalf("post-panic RunWithConfigJSON rc=%d, want 0 (stderr=%s)", rc, stderr.String())
			}
		case <-time.After(5 * time.Second):
			t.Fatalf("deadlock: c.mu remained locked after recovered panic in Stop()")
		}

		ctrl.Stop()
		if ctrl.IsRunning() {
			t.Fatalf("expected controller stopped cleanly after restart")
		}
		if !strings.Contains(panicStdout.String(), StoppedBanner) {
			t.Fatalf("expected StoppedBanner on subsequent clean Stop(), got %q", panicStdout.String())
		}
	})

	// Subtest 2: Panic inside Start() (startWithConfig while c.mu is held) MUST
	// unlock c.mu via defer so subsequent RunWithConfigJSON() succeeds cleanly.
	t.Run("panic_during_start", func(t *testing.T) {
		var stdout syncBuffer
		panicStderr := &panicOnceWriter{matchSub: "libznn: node start failed"}
		ctrl := newController(&stdout, panicStderr)

		badStartJSON := fmt.Sprintf(`{
			"DataPath": %q,
			"GenesisFile": %q,
			"LogLevel": "error",
			"RPC": {"EnableHTTP": false, "EnableWS": false},
			"Net": {"ListenHost": "127.0.0.1", "ListenPort": 0, "Seeders": [], "PeerstoreDir": ""}
		}`, dir, filepath.Join(dir, "does-not-exist-genesis.json"))

		if rc := ctrl.RunWithConfigJSON(badStartJSON); rc != 1 {
			t.Fatalf("panicking Start rc=%d, want 1", rc)
		}
		if !strings.Contains(panicStderr.String(), "recovered panic in RunNodeWithConfig") {
			t.Fatalf("expected recovered panic log in stderr, got %q", panicStderr.String())
		}

		done := make(chan int, 1)
		go func() {
			done <- ctrl.RunWithConfigJSON(validCfgJSON)
		}()

		select {
		case rc := <-done:
			if rc != 0 {
				ctrl.Stop()
				t.Fatalf("post-start-panic RunWithConfigJSON rc=%d, want 0 (stderr=%s)", rc, panicStderr.String())
			}
		case <-time.After(5 * time.Second):
			t.Fatalf("deadlock: c.mu remained locked after recovered panic in Start()")
		}

		ctrl.Stop()
		if ctrl.IsRunning() {
			t.Fatalf("expected controller stopped after clean post-panic start")
		}
	})
}
