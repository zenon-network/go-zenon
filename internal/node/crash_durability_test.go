package node

import (
	"bufio"
	"context"
	"errors"
	"fmt"
	"io"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/zenon-network/go-zenon-v1/internal/chain"
	"github.com/zenon-network/go-zenon-v1/internal/nom"
	"github.com/zenon-network/go-zenon-v1/internal/storage"
	"github.com/zenon-network/go-zenon-v1/internal/types"
)

// TestNodeNomStoreCrashDurabilityUnderSIGKILL verifies that small committed
// momentums (~3 KiB total — well below Pebble v2's 32 KiB LogWriter block size)
// are flushed and fsynced to disk immediately via nomOpts.SyncWrites = true,
// surviving an abrupt SIGKILL with zero rolled-back momentums and clean
// ChainCache startup alignment.
func TestNodeNomStoreCrashDurabilityUnderSIGKILL(t *testing.T) {
	const envDir = "GO_ZENON_SIGKILL_TEST_DIR"
	if dataDir := os.Getenv(envDir); dataDir != "" {
		runSIGKILLDurabilityChild(t, dataDir)
		return
	}

	dataDir := t.TempDir()
	cmd := exec.Command(os.Args[0], "-test.run=^TestNodeNomStoreCrashDurabilityUnderSIGKILL$")
	cmd.Env = append(os.Environ(), envDir+"="+dataDir)
	stdout, err := cmd.StdoutPipe()
	if err != nil {
		t.Fatalf("StdoutPipe: %v", err)
	}
	cmd.Stderr = os.Stderr
	if err := cmd.Start(); err != nil {
		t.Fatalf("start child: %v", err)
	}

	var committedHash types.Hash
	gotLine := make(chan error, 1)
	go func() {
		sc := bufio.NewScanner(stdout)
		for sc.Scan() {
			line := sc.Text()
			if strings.HasPrefix(line, "COMMITTED ") {
				h, pErr := types.ParseHash(strings.TrimSpace(strings.TrimPrefix(line, "COMMITTED ")))
				if pErr != nil {
					gotLine <- pErr
					return
				}
				committedHash = h
				gotLine <- nil
				return
			}
		}
		if sErr := sc.Err(); sErr != nil {
			gotLine <- sErr
			return
		}
		gotLine <- io.EOF
	}()

	select {
	case err := <-gotLine:
		if err != nil {
			_ = cmd.Process.Kill()
			_ = cmd.Wait()
			t.Fatalf("child failed before commit signal: %v", err)
		}
	case <-time.After(20 * time.Second):
		_ = cmd.Process.Kill()
		_ = cmd.Wait()
		t.Fatalf("timed out waiting for child commit")
	}

	// Abruptly kill the child without calling Node.Stop(): SIGKILL on Unix,
	// TerminateProcess on Windows.
	if err := cmd.Process.Kill(); err != nil {
		t.Fatalf("kill child: %v", err)
	}
	_ = cmd.Wait()

	// Reopen the exact same DataPath and assert ZERO momentums were lost. The
	// reopen also needs the killed child's DataPath lock to have been released
	// by the OS, with its .lock file still on disk (LUP-161).
	cfg := DefaultConfig()
	cfg.DataPath = dataDir
	cfg.WalletPath = filepath.Join(dataDir, "wallet")
	cfg.RPC.EnableHTTP = false
	cfg.RPC.EnableWS = false
	cfg.Net.PeerstoreDir = new(string)

	// Windows can finish closing a terminated process's handles and releasing
	// its locks shortly after the process is reported as exited, so allow a
	// bounded wait for ErrDataDirLocked only, as lock_test.go does. A failed
	// Start has already torn down everything it opened, and each attempt
	// uses a fresh Node. A lock that is never released fails here.
	var reopened *Node
	deadline := time.Now().Add(10 * time.Second)
	for {
		n, err := New(cfg, Options{
			SharedCacheBytes:    4 << 20,
			PebbleMemTableBytes: 2 << 20,
			DisableP2P:          true,
			LogWriter:           io.Discard,
		})
		if err != nil {
			t.Fatalf("reopen New: %v", err)
		}
		err = n.Start(context.Background())
		if err == nil {
			reopened = n
			break
		}
		if !errors.Is(err, ErrDataDirLocked) || time.Now().After(deadline) {
			t.Fatalf("reopen Start: %v", err)
		}
		time.Sleep(50 * time.Millisecond)
	}
	defer func() { _ = reopened.Stop() }()

	if gotH := reopened.MomentumPool().Height(); gotH != 4 {
		t.Fatalf("reopened MomentumPool.Height() = %d, want 4 (Pebble WAL lost committed momentums on SIGKILL!)", gotH)
	}
	if gotHash := reopened.MomentumPool().Hash(); gotHash != committedHash {
		t.Fatalf("reopened MomentumPool.Hash() = %s, want %s", gotHash, committedHash)
	}
	if ccH := reopened.ChainCache().Height(); ccH != 4 {
		t.Fatalf("reopened ChainCache.Height() = %d, want 4", ccH)
	}
	if ccHash := reopened.ChainCache().Hash(); ccHash != committedHash {
		t.Fatalf("reopened ChainCache.Hash() = %s, want %s", ccHash, committedHash)
	}
}

func runSIGKILLDurabilityChild(t *testing.T, dataDir string) {
	cfg := DefaultConfig()
	cfg.DataPath = dataDir
	cfg.WalletPath = filepath.Join(dataDir, "wallet")
	cfg.RPC.EnableHTTP = false
	cfg.RPC.EnableWS = false
	cfg.Net.PeerstoreDir = new(string)

	n, err := New(cfg, Options{
		SharedCacheBytes:    4 << 20,
		PebbleMemTableBytes: 2 << 20,
		DisableP2P:          true,
		LogWriter:           io.Discard,
	})
	if err != nil {
		t.Fatalf("child New: %v", err)
	}
	if err := n.Start(context.Background()); err != nil {
		t.Fatalf("child Start: %v", err)
	}

	mp := n.MomentumPool()
	prevHash := mp.Hash()
	var prevTS uint64 = 1700000000
	if ms, rel := mp.GetFrontierMomentumStore(); ms != nil {
		if m1, err := ms.ByHeight(1); err == nil && m1 != nil {
			prevTS = m1.TimestampUnix
		}
		rel()
	}

	var lastHash types.Hash
	for h := uint64(2); h <= 4; h++ {
		m := &nom.Momentum{
			Version:         1,
			ChainIdentifier: n.Params().ChainIdentifier(),
			PreviousHash:    prevHash,
			Height:          h,
			TimestampUnix:   prevTS + (h-1)*10,
		}
		m.Hash = m.ComputeHash()
		if err := mp.AddMomentumTransaction(&chain.MomentumTransaction{
			Detailed: &nom.DetailedMomentum{Momentum: m},
			Changes:  storage.NewPatch(),
		}); err != nil {
			t.Fatalf("child AddMomentumTransaction(h=%d): %v", h, err)
		}
		prevHash = m.Hash
		lastHash = m.Hash
	}

	// Signal parent and intentionally block WITHOUT calling n.Stop() so parent sends SIGKILL.
	fmt.Printf("COMMITTED %s\n", lastHash)
	_ = os.Stdout.Sync()
	select {}
}
