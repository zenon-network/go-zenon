//go:build windows

package node

import (
	"errors"
	"os"
	"path/filepath"
	"syscall"
	"testing"
)

const (
	ioReparseTagSymlink    = 0xA000000C // IO_REPARSE_TAG_SYMLINK
	ioReparseTagMountPoint = 0xA0000003 // IO_REPARSE_TAG_MOUNT_POINT (junction)
	ioReparseTagCloud      = 0x9000001A // IO_REPARSE_TAG_CLOUD (OneDrive placeholder)

	errorInvalidParameter syscall.Errno = 87 // ERROR_INVALID_PARAMETER
)

// noTagInfoVolume stands in for the FileAttributeTagInfo query on a file system
// that does not implement it. Like FAT, it fails every query with
// ERROR_INVALID_PARAMETER. It counts the queries it receives.
type noTagInfoVolume struct{ queries int }

func (v *noTagInfoVolume) query(syscall.Handle) (fileAttributeTagInfo, error) {
	v.queries++
	return fileAttributeTagInfo{}, errorInvalidParameter
}

// symlinkOrSkip creates a symbolic link, and skips the test when the account
// is not allowed to create one.
func symlinkOrSkip(t *testing.T, target, link string) {
	t.Helper()
	if err := os.Symlink(target, link); err != nil {
		if errors.Is(err, syscall.ERROR_PRIVILEGE_NOT_HELD) {
			t.Skipf("creating symbolic links needs Developer Mode or SeCreateSymbolicLinkPrivilege: %v", err)
		}
		t.Fatalf("Symlink: %v", err)
	}
}

// TestDirLockExcludesPreviousReleaseMarkerHolder covers a running node from
// the release before LUP-161. Its Windows lock was an O_EXCL marker: it created
// .lock with os.OpenFile(O_CREATE|O_EXCL|O_RDWR), kept that handle open (read
// and write access, read and write sharing) and took no byte-range lock. The
// new lock must still refuse to start beside it, and must reuse the .lock it
// leaves behind once it exits or crashes.
func TestDirLockExcludesPreviousReleaseMarkerHolder(t *testing.T) {
	dir := t.TempDir()
	lockPath := filepath.Join(dir, LockFilename)

	old, err := os.OpenFile(lockPath, os.O_CREATE|os.O_EXCL|os.O_RDWR, 0o600)
	if err != nil {
		t.Fatalf("open marker like the previous release: %v", err)
	}
	oldClosed := false
	t.Cleanup(func() {
		if !oldClosed {
			_ = old.Close()
		}
	})

	if l, err := acquireDirLock(dir); !errors.Is(err, ErrDataDirLocked) {
		if l != nil {
			_ = l.Release()
		}
		t.Fatalf("acquire while a previous-release node holds .lock = %v, want ErrDataDirLocked", err)
	}

	// The previous-release node exits or is killed: the OS closes its handle
	// and the marker stays on disk.
	oldClosed = true
	if err := old.Close(); err != nil {
		t.Fatalf("close marker handle: %v", err)
	}
	if _, err := os.Stat(lockPath); err != nil {
		t.Fatalf("marker should still exist: %v", err)
	}

	l, err := acquireDirLock(dir)
	if err != nil {
		t.Fatalf("acquire over the previous release's leftover marker: %v", err)
	}
	defer func() {
		if err := l.Release(); err != nil {
			t.Errorf("Release: %v", err)
		}
	}()

	// While held, the previous release cannot start (its O_EXCL create sees an
	// existing file), no other process can open .lock for writing, and a
	// reader that shares write access still can.
	if f, err := os.OpenFile(lockPath, os.O_CREATE|os.O_EXCL|os.O_RDWR, 0o600); err == nil {
		_ = f.Close()
		t.Fatal("previous-release O_EXCL create succeeded while the lock is held")
	} else if !errors.Is(err, os.ErrExist) && !errors.Is(err, errorSharingViolation) {
		t.Fatalf("previous-release O_EXCL create while held = %v, want ErrExist or ERROR_SHARING_VIOLATION", err)
	}
	if f, err := os.OpenFile(lockPath, os.O_RDWR, 0); !errors.Is(err, errorSharingViolation) {
		if f != nil {
			_ = f.Close()
		}
		t.Fatalf("open for writing while held = %v, want ERROR_SHARING_VIOLATION", err)
	}
	f, err := os.Open(lockPath)
	if err != nil {
		t.Fatalf("read-only open while held: %v", err)
	}
	_ = f.Close()
	if err := os.Remove(lockPath); err == nil {
		t.Fatal(".lock was deleted while the lock is held")
	}
}

// TestDirLockRefusesSymlinkedLockFile checks that a .lock that is a symbolic
// link is refused instead of locking its target.
func TestDirLockRefusesSymlinkedLockFile(t *testing.T) {
	dir := t.TempDir()
	targetDir := t.TempDir()

	// Hold the target's lock first. If acquireDirLock followed the link it
	// would report ErrDataDirLocked; refusing the link itself must not.
	target, err := acquireDirLock(targetDir)
	if err != nil {
		t.Fatalf("lock target dir: %v", err)
	}
	defer func() {
		if err := target.Release(); err != nil {
			t.Errorf("Release target: %v", err)
		}
	}()

	symlinkOrSkip(t, filepath.Join(targetDir, LockFilename), filepath.Join(dir, LockFilename))

	l, err := acquireDirLock(dir)
	if err == nil {
		_ = l.Release()
		t.Fatal("acquired the DataPath lock through a symlinked .lock")
	}
	if errors.Is(err, ErrDataDirLocked) || !errors.Is(err, errLockFileNotRegular) {
		t.Fatalf("acquire through a symlinked .lock = %v, want errLockFileNotRegular", err)
	}

	// The refusal does not depend on the target being locked.
	if err := target.Release(); err != nil {
		t.Fatalf("Release target: %v", err)
	}
	if l, err := acquireDirLock(dir); !errors.Is(err, errLockFileNotRegular) {
		if l != nil {
			_ = l.Release()
		}
		t.Fatalf("acquire through a symlinked .lock with an unlocked target = %v, want errLockFileNotRegular", err)
	}
}

// TestDirLockAcquiresWithoutFileAttributeTagInfo covers a DataPath on a FAT
// volume, where GetFileInformationByHandleEx(FileAttributeTagInfo) fails with
// ERROR_INVALID_PARAMETER. A .lock that is not a reparse point must be locked
// without that query; asking unconditionally failed every start there.
func TestDirLockAcquiresWithoutFileAttributeTagInfo(t *testing.T) {
	dir := t.TempDir()
	fat := &noTagInfoVolume{}

	// First start: .lock is created.
	l, err := acquireDirLockWith(dir, fat.query)
	if err != nil {
		t.Fatalf("acquire on a volume without FileAttributeTagInfo: %v", err)
	}
	if l2, err := acquireDirLockWith(dir, fat.query); !errors.Is(err, ErrDataDirLocked) {
		if l2 != nil {
			_ = l2.Release()
		}
		_ = l.Release()
		t.Fatalf("second acquire while held = %v, want ErrDataDirLocked", err)
	}
	if err := l.Release(); err != nil {
		t.Fatalf("Release: %v", err)
	}

	// Later start: the .lock left on disk is reused.
	l, err = acquireDirLockWith(dir, fat.query)
	if err != nil {
		t.Fatalf("reacquire over the existing .lock on a volume without FileAttributeTagInfo: %v", err)
	}
	if err := l.Release(); err != nil {
		t.Fatalf("Release reacquired lock: %v", err)
	}

	if fat.queries != 0 {
		t.Fatalf("FileAttributeTagInfo was queried %d times for a .lock that is not a reparse point, want 0", fat.queries)
	}
}

// TestDirLockRefusesReparsePointWithUnreadableTag checks that only a file that
// is not a reparse point skips the tag query. A .lock that is a reparse point
// whose tag cannot be read is refused, without following or keeping it open.
func TestDirLockRefusesReparsePointWithUnreadableTag(t *testing.T) {
	dir := t.TempDir()
	link := filepath.Join(dir, LockFilename)
	target := filepath.Join(t.TempDir(), LockFilename)
	symlinkOrSkip(t, target, link)

	vol := &noTagInfoVolume{}
	l, err := acquireDirLockWith(dir, vol.query)
	if err == nil {
		_ = l.Release()
		t.Fatal("acquired the DataPath lock on a reparse point whose tag could not be read")
	}
	if errors.Is(err, ErrDataDirLocked) || !errors.Is(err, errorInvalidParameter) {
		t.Fatalf("acquire on a reparse point with an unreadable tag = %v, want the tag query's error", err)
	}
	if vol.queries != 1 {
		t.Fatalf("FileAttributeTagInfo was queried %d times for a reparse point, want 1", vol.queries)
	}

	// The link itself was opened, so its missing target was not created.
	if _, err := os.Stat(target); !errors.Is(err, os.ErrNotExist) {
		t.Fatalf("stat symlink target after a refused acquire = %v, want not exist", err)
	}
	// The open denies delete sharing, so a handle left open would fail this.
	if err := os.Remove(link); err != nil {
		t.Fatalf("remove the symlinked .lock after a refused acquire: %v", err)
	}
}

// TestDirLockFileAttributes checks what lockFileAttributes reports for a
// regular file, a directory and a symbolic link, and that it issues the tag
// query only for the reparse point.
func TestDirLockFileAttributes(t *testing.T) {
	const reparseOrDirectory = syscall.FILE_ATTRIBUTE_REPARSE_POINT | syscall.FILE_ATTRIBUTE_DIRECTORY

	t.Run("regular file", func(t *testing.T) {
		h, err := openLockFile(filepath.Join(t.TempDir(), LockFilename))
		if err != nil {
			t.Fatalf("openLockFile: %v", err)
		}
		t.Cleanup(func() { _ = syscall.CloseHandle(h) })

		vol := &noTagInfoVolume{}
		info, err := lockFileAttributes(h, vol.query)
		if err != nil {
			t.Fatalf("lockFileAttributes: %v", err)
		}
		if vol.queries != 0 {
			t.Errorf("FileAttributeTagInfo was queried %d times, want 0", vol.queries)
		}
		if info.FileAttributes&reparseOrDirectory != 0 || info.ReparseTag != 0 {
			t.Errorf("info = %+v, want neither a directory nor a reparse point", info)
		}
		if !isPlainLockFile(info) {
			t.Errorf("isPlainLockFile(%+v) = false, want true", info)
		}
	})

	// A directory cannot be opened by openLockFile, which does not pass
	// FILE_FLAG_BACKUP_SEMANTICS. Open one directly to check that its
	// attribute is still reported when the tag query is skipped.
	t.Run("directory", func(t *testing.T) {
		p, err := syscall.UTF16PtrFromString(t.TempDir())
		if err != nil {
			t.Fatalf("UTF16PtrFromString: %v", err)
		}
		h, err := syscall.CreateFile(p, 0,
			syscall.FILE_SHARE_READ|syscall.FILE_SHARE_WRITE|syscall.FILE_SHARE_DELETE,
			nil, syscall.OPEN_EXISTING, syscall.FILE_FLAG_BACKUP_SEMANTICS, 0)
		if err != nil {
			t.Fatalf("open directory: %v", err)
		}
		t.Cleanup(func() { _ = syscall.CloseHandle(h) })

		vol := &noTagInfoVolume{}
		info, err := lockFileAttributes(h, vol.query)
		if err != nil {
			t.Fatalf("lockFileAttributes: %v", err)
		}
		if vol.queries != 0 {
			t.Errorf("FileAttributeTagInfo was queried %d times, want 0", vol.queries)
		}
		if info.FileAttributes&reparseOrDirectory != syscall.FILE_ATTRIBUTE_DIRECTORY {
			t.Errorf("info = %+v, want a directory that is not a reparse point", info)
		}
		if isPlainLockFile(info) {
			t.Errorf("isPlainLockFile(%+v) = true, want false", info)
		}
	})

	t.Run("symbolic link", func(t *testing.T) {
		dir := t.TempDir()
		link := filepath.Join(dir, LockFilename)
		symlinkOrSkip(t, filepath.Join(dir, "target"), link)
		h, err := openLockFile(link)
		if err != nil {
			t.Fatalf("openLockFile: %v", err)
		}
		t.Cleanup(func() { _ = syscall.CloseHandle(h) })

		queries := 0
		info, err := lockFileAttributes(h, func(h syscall.Handle) (fileAttributeTagInfo, error) {
			queries++
			return getFileAttributeTagInfo(h)
		})
		if err != nil {
			t.Fatalf("lockFileAttributes: %v", err)
		}
		if queries != 1 {
			t.Errorf("FileAttributeTagInfo was queried %d times, want 1", queries)
		}
		if info.FileAttributes&reparseOrDirectory != syscall.FILE_ATTRIBUTE_REPARSE_POINT || info.ReparseTag != ioReparseTagSymlink {
			t.Errorf("info = %+v, want a reparse point with tag 0x%x", info, uint32(ioReparseTagSymlink))
		}
		if isPlainLockFile(info) {
			t.Errorf("isPlainLockFile(%+v) = true, want false", info)
		}
	})
}

func TestDirLockIsPlainLockFile(t *testing.T) {
	for _, tc := range []struct {
		name string
		info fileAttributeTagInfo
		want bool
	}{
		{"regular", fileAttributeTagInfo{FileAttributes: syscall.FILE_ATTRIBUTE_ARCHIVE}, true},
		{"directory", fileAttributeTagInfo{FileAttributes: syscall.FILE_ATTRIBUTE_DIRECTORY}, false},
		{"symlink", fileAttributeTagInfo{FileAttributes: syscall.FILE_ATTRIBUTE_REPARSE_POINT, ReparseTag: ioReparseTagSymlink}, false},
		{"junction", fileAttributeTagInfo{FileAttributes: syscall.FILE_ATTRIBUTE_REPARSE_POINT | syscall.FILE_ATTRIBUTE_DIRECTORY, ReparseTag: ioReparseTagMountPoint}, false},
		{"cloud placeholder", fileAttributeTagInfo{FileAttributes: syscall.FILE_ATTRIBUTE_REPARSE_POINT, ReparseTag: ioReparseTagCloud}, true},
	} {
		if got := isPlainLockFile(tc.info); got != tc.want {
			t.Errorf("%s: isPlainLockFile(%+v) = %v, want %v", tc.name, tc.info, got, tc.want)
		}
	}
}
