//go:build !unix && !windows

// Fallback DataPath lock for targets with neither flock nor LockFileEx
// (plan9, js/wasm, wasip1). None is a supported validator target, and
// internal/node does not build on them today because its storage and p2p
// dependencies do not.
//
// The lock is an O_EXCL marker file, so it fails closed: a .lock left by an
// unclean exit blocks the next start until an operator removes it. It is never
// removed automatically, because these targets offer no reliable way to tell a
// stale marker from a live holder.

package node

import (
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"sync"
)

// LockFilename is the per-DataPath singleton lock file name (spec/08 §4.1, OWNERSHIP.tsv).
const LockFilename = ".lock"

// ErrDataDirLocked is returned when another znnd instance holds the DataPath lock.
var ErrDataDirLocked = errors.New("node: data directory is already locked by another process")

type dirLock struct {
	mu   sync.Mutex
	file *os.File
	path string
}

func acquireDirLock(dir string) (*dirLock, error) {
	if dir == "" {
		return nil, fmt.Errorf("%w: empty data path", ErrInvalidConfig)
	}
	if err := os.MkdirAll(dir, 0o700); err != nil {
		return nil, fmt.Errorf("node: create data dir %q: %w", dir, err)
	}
	lockPath := filepath.Join(dir, LockFilename)
	f, err := os.OpenFile(lockPath, os.O_CREATE|os.O_EXCL|os.O_RDWR, 0o600)
	if err != nil {
		if errors.Is(err, os.ErrExist) {
			return nil, fmt.Errorf("%w: %s (this platform cannot release the lock after an unclean exit; "+
				"if no znnd process is using the data directory, delete the file and restart)", ErrDataDirLocked, lockPath)
		}
		return nil, fmt.Errorf("node: open lock file %q: %w", lockPath, err)
	}
	_ = os.Chmod(dir, 0o700)
	return &dirLock{file: f, path: lockPath}, nil
}

func (l *dirLock) Release() error {
	if l == nil {
		return nil
	}
	l.mu.Lock()
	defer l.mu.Unlock()
	if l.file == nil {
		return nil
	}
	f := l.file
	path := l.path
	l.file = nil
	closeErr := f.Close()
	removeErr := os.Remove(path)
	if closeErr != nil {
		return closeErr
	}
	if removeErr != nil && !errors.Is(removeErr, os.ErrNotExist) {
		return removeErr
	}
	return nil
}
