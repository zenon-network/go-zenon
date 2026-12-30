//go:build unix || windows

package node

import (
	"bufio"
	"errors"
	"fmt"
	"io"
	"os"
	"os/exec"
	"path/filepath"
	"testing"
	"time"
)

// staleLockReuseSupported reports whether a .lock left behind by an unclean
// exit is reused on the next start. It is true for the flock and LockFileEx
// locks; the lock_other.go fallback fails closed instead.
const staleLockReuseSupported = true

// TestDirLockReusesStaleUnlockedFile covers LUP-161: a .lock file that exists
// but is not locked by anyone (left by a crash, a kill or a power loss) must not
// block acquisition, while a live holder still excludes a second acquirer.
func TestDirLockReusesStaleUnlockedFile(t *testing.T) {
	dir := t.TempDir()
	lockPath := filepath.Join(dir, LockFilename)
	if err := os.WriteFile(lockPath, []byte("stale"), 0o600); err != nil {
		t.Fatalf("pre-create stale .lock: %v", err)
	}

	l1, err := acquireDirLock(dir)
	if err != nil {
		t.Fatalf("acquire over stale .lock: %v", err)
	}
	if l, err := acquireDirLock(dir); !errors.Is(err, ErrDataDirLocked) {
		if l != nil {
			_ = l.Release()
		}
		_ = l1.Release()
		t.Fatalf("second acquire while held = %v, want ErrDataDirLocked", err)
	}

	if err := l1.Release(); err != nil {
		t.Fatalf("Release: %v", err)
	}
	if err := l1.Release(); err != nil {
		t.Fatalf("second Release (idempotent): %v", err)
	}
	if _, err := os.Stat(lockPath); err != nil {
		t.Fatalf(".lock should stay on disk after Release: %v", err)
	}

	l2, err := acquireDirLock(dir)
	if err != nil {
		t.Fatalf("reacquire after Release: %v", err)
	}
	if err := l2.Release(); err != nil {
		t.Fatalf("Release reacquired lock: %v", err)
	}
}

// TestDirLockRejectsDirectoryAtLockPath checks that a directory named .lock is
// reported as an error opening the lock file, not as a live lock holder.
func TestDirLockRejectsDirectoryAtLockPath(t *testing.T) {
	dir := t.TempDir()
	if err := os.Mkdir(filepath.Join(dir, LockFilename), 0o700); err != nil {
		t.Fatalf("mkdir .lock: %v", err)
	}
	l, err := acquireDirLock(dir)
	if err == nil {
		_ = l.Release()
		t.Fatal("acquired the DataPath lock on a directory named .lock")
	}
	if errors.Is(err, ErrDataDirLocked) {
		t.Fatalf("directory named .lock reported as a live holder: %v", err)
	}
}

const dirLockHolderEnv = "GO_ZENON_DIRLOCK_HOLDER_DIR"

// TestDirLockReleasedWhenHolderProcessIsKilled covers LUP-161 across
// processes: while another process holds the DataPath lock it excludes this
// one, and once that process is killed (SIGKILL on Unix, TerminateProcess on
// Windows) without releasing, the OS drops the lock and the .lock file it left
// behind can be locked again.
func TestDirLockReleasedWhenHolderProcessIsKilled(t *testing.T) {
	if dir := os.Getenv(dirLockHolderEnv); dir != "" {
		holdDirLockUntilStdinCloses(dir)
		return
	}

	dir := t.TempDir()
	cmd := exec.Command(os.Args[0], "-test.run=^TestDirLockReleasedWhenHolderProcessIsKilled$")
	cmd.Env = append(os.Environ(), dirLockHolderEnv+"="+dir)
	cmd.Stderr = os.Stderr
	stdin, err := cmd.StdinPipe()
	if err != nil {
		t.Fatalf("StdinPipe: %v", err)
	}
	stdout, err := cmd.StdoutPipe()
	if err != nil {
		t.Fatalf("StdoutPipe: %v", err)
	}
	if err := cmd.Start(); err != nil {
		t.Fatalf("start holder: %v", err)
	}
	// Registered after t.TempDir, so it runs first and the holder is gone
	// before the directory is removed.
	t.Cleanup(func() {
		_ = cmd.Process.Kill()
		_ = stdin.Close()
		_ = cmd.Wait()
	})

	ready := make(chan string, 1)
	go func() {
		sc := bufio.NewScanner(stdout)
		if sc.Scan() {
			ready <- sc.Text()
			return
		}
		ready <- fmt.Sprintf("no output (scan error: %v)", sc.Err())
	}()
	select {
	case line := <-ready:
		if line != "LOCKED" {
			t.Fatalf("holder did not lock: %s", line)
		}
	case <-time.After(20 * time.Second):
		t.Fatal("timed out waiting for holder to lock")
	}

	if l, err := acquireDirLock(dir); !errors.Is(err, ErrDataDirLocked) {
		if l != nil {
			_ = l.Release()
		}
		t.Fatalf("acquire while another process holds the lock = %v, want ErrDataDirLocked", err)
	}

	if err := cmd.Process.Kill(); err != nil {
		t.Fatalf("kill holder: %v", err)
	}
	_ = cmd.Wait()

	if _, err := os.Stat(filepath.Join(dir, LockFilename)); err != nil {
		t.Fatalf("killed holder's .lock should still exist: %v", err)
	}

	// Windows may release a terminated process's byte-range locks with a short
	// delay, so allow a bounded wait. A lock that is never released fails here.
	deadline := time.Now().Add(10 * time.Second)
	for {
		l, err := acquireDirLock(dir)
		if err == nil {
			if err := l.Release(); err != nil {
				t.Fatalf("Release: %v", err)
			}
			return
		}
		if !errors.Is(err, ErrDataDirLocked) || time.Now().After(deadline) {
			t.Fatalf("acquire after the holder was killed: %v", err)
		}
		time.Sleep(50 * time.Millisecond)
	}
}

// holdDirLockUntilStdinCloses runs in the child process. It never releases the
// lock on the path the parent tests: the parent kills it while it is blocked on
// stdin. If the parent dies first, stdin reaches EOF and the child exits.
func holdDirLockUntilStdinCloses(dir string) {
	lk, err := acquireDirLock(dir)
	if err != nil {
		fmt.Printf("ERROR %v\n", err)
		os.Exit(1)
	}
	fmt.Println("LOCKED")
	_, _ = io.Copy(io.Discard, os.Stdin)
	_ = lk.Release()
}
