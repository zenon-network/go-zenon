//go:build windows

package node

import (
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"strings"
	"sync"
	"syscall"
	"unsafe"
)

// LockFilename is the per-DataPath singleton lock file name (spec/08 §4.1, OWNERSHIP.tsv).
const LockFilename = ".lock"

// ErrDataDirLocked is returned when another znnd instance holds the DataPath lock.
var ErrDataDirLocked = errors.New("node: data directory is already locked by another process")

// errLockFileNotRegular is returned when <DataPath>/.lock is a directory, or a
// symbolic link, junction or other name-surrogate reparse point.
var errLockFileNotRegular = errors.New("not a regular file (directory, symbolic link or junction); " +
	"remove it if no process is using the data directory")

// Win32 values from winbase.h, minwinbase.h, winnt.h and winerror.h. The
// standard library binds LockFileEx, UnlockFileEx and
// GetFileInformationByHandleEx only in internal/syscall/windows, and go.mod
// carries no direct golang.org/x/sys dependency (spec/02 §3.2), so the
// kernel32 entry points are bound here the same way the standard library
// binds them.
const (
	lockfileFailImmediately = 0x00000001 // LOCKFILE_FAIL_IMMEDIATELY
	lockfileExclusiveLock   = 0x00000002 // LOCKFILE_EXCLUSIVE_LOCK

	errorSharingViolation syscall.Errno = 32 // ERROR_SHARING_VIOLATION
	errorLockViolation    syscall.Errno = 33 // ERROR_LOCK_VIOLATION

	fileAttributeTagInfoClass = 9          // FileAttributeTagInfo (FILE_INFO_BY_HANDLE_CLASS)
	reparseTagNameSurrogate   = 0x20000000 // IsReparseTagNameSurrogate bit

	// The lock covers the maximal byte range starting at offset 0, matching
	// cmd/go's filelock_windows.go. Nothing reads or writes .lock contents.
	lockRangeLow  = ^uint32(0)
	lockRangeHigh = ^uint32(0)

	// MAX_PATH minus room for an 8.3 file name, the threshold os.OpenFile
	// uses before it adds the \\?\ prefix.
	maxShortPath = 248
)

var (
	// The syscall package registers kernel32.dll as a system DLL, so
	// NewLazyDLL resolves it from System32 only, never via the DLL search path.
	modkernel32                      = syscall.NewLazyDLL("kernel32.dll")
	procLockFileEx                   = modkernel32.NewProc("LockFileEx")
	procUnlockFileEx                 = modkernel32.NewProc("UnlockFileEx")
	procGetFileInformationByHandleEx = modkernel32.NewProc("GetFileInformationByHandleEx")
)

func lockFileEx(h syscall.Handle, flags, reserved, bytesLow, bytesHigh uint32, ol *syscall.Overlapped) error {
	r1, _, e1 := syscall.SyscallN(procLockFileEx.Addr(), uintptr(h), uintptr(flags), uintptr(reserved),
		uintptr(bytesLow), uintptr(bytesHigh), uintptr(unsafe.Pointer(ol)))
	if r1 == 0 {
		return winErrno(e1)
	}
	return nil
}

func unlockFileEx(h syscall.Handle, reserved, bytesLow, bytesHigh uint32, ol *syscall.Overlapped) error {
	r1, _, e1 := syscall.SyscallN(procUnlockFileEx.Addr(), uintptr(h), uintptr(reserved),
		uintptr(bytesLow), uintptr(bytesHigh), uintptr(unsafe.Pointer(ol)))
	if r1 == 0 {
		return winErrno(e1)
	}
	return nil
}

// fileAttributeTagInfo is FILE_ATTRIBUTE_TAG_INFO.
type fileAttributeTagInfo struct {
	FileAttributes uint32
	ReparseTag     uint32
}

// tagInfoQuery reads FILE_ATTRIBUTE_TAG_INFO from an open handle. Outside
// tests it is always getFileAttributeTagInfo; tests pass a stand-in for a file
// system that does not implement the information class.
type tagInfoQuery func(syscall.Handle) (fileAttributeTagInfo, error)

// getFileAttributeTagInfo calls GetFileInformationByHandleEx with
// FileAttributeTagInfo. Not every file system implements that class, so call it
// through lockFileAttributes, which asks only when the file is a reparse point.
func getFileAttributeTagInfo(h syscall.Handle) (fileAttributeTagInfo, error) {
	var info fileAttributeTagInfo
	r1, _, e1 := syscall.SyscallN(procGetFileInformationByHandleEx.Addr(), uintptr(h),
		fileAttributeTagInfoClass, uintptr(unsafe.Pointer(&info)), unsafe.Sizeof(info))
	if r1 == 0 {
		return info, winErrno(e1)
	}
	return info, nil
}

// lockFileAttributes returns the attributes of the open file and, only when it
// is a reparse point, its reparse tag.
//
// The attributes come from GetFileInformationByHandle, which every file system
// answers. FileAttributeTagInfo is queried only for a file flagged
// FILE_ATTRIBUTE_REPARSE_POINT, as os.Stat does: FAT volumes do not implement
// that information class and fail it with ERROR_INVALID_PARAMETER, so an
// unconditional query would stop every start on a FAT-formatted DataPath. A
// file that is not a reparse point cannot be a symbolic link or junction, so
// skipping the query loses nothing.
//
// If the tag of a reparse point cannot be read, the error is returned and the
// caller refuses the file, because it cannot be shown not to be a link.
func lockFileAttributes(h syscall.Handle, queryTag tagInfoQuery) (fileAttributeTagInfo, error) {
	var d syscall.ByHandleFileInformation
	if err := syscall.GetFileInformationByHandle(h, &d); err != nil {
		return fileAttributeTagInfo{}, fmt.Errorf("GetFileInformationByHandle: %w", err)
	}
	info := fileAttributeTagInfo{FileAttributes: d.FileAttributes}
	if d.FileAttributes&syscall.FILE_ATTRIBUTE_REPARSE_POINT == 0 {
		return info, nil
	}
	tag, err := queryTag(h)
	if err != nil {
		return info, fmt.Errorf("GetFileInformationByHandleEx(FileAttributeTagInfo): %w", err)
	}
	info.ReparseTag = tag.ReparseTag
	return info, nil
}

// winErrno never returns a nil error for a failed call, even if GetLastError
// was not set.
func winErrno(e syscall.Errno) error {
	if e == 0 {
		return syscall.EINVAL
	}
	return e
}

// dirLock holds <DataPath>/.lock open with write and delete sharing denied,
// plus an exclusive non-blocking LockFileEx lock on the same handle.
//
// Both belong to the open handle, so Windows drops them when the handle is
// closed, including when the process exits, crashes or is killed with
// TerminateProcess. A .lock file left behind by an unclean exit is therefore
// reopened and relocked on the next start instead of blocking it (LUP-161).
// Windows can finish closing a terminated process's handles and releasing its
// locks with a short delay, so an immediate automatic restart can briefly
// still see ErrDataDirLocked; retrying after a moment succeeds.
//
// Denying write sharing also excludes the earlier Windows release, which used
// .lock as an O_EXCL marker file: it held .lock open for writing with no
// byte-range lock, so LockFileEx alone would not see it. Rolling back to that
// release requires stopping every process using the DataPath (znnd and any
// libznn host) and then deleting .lock, because it refuses to start while the
// file exists and this lock never deletes it (see running-a-node.md).
//
// Unlike lock_unix.go, this does not restrict the directory's permissions:
// os.Chmod cannot express owner-only access on Windows, and rewriting the
// directory DACL would propagate to every file under it on each start. The
// DataPath keeps the ACL it inherits from its parent; under the default
// %LOCALAPPDATA% that grants only the user, SYSTEM and Administrators.
type dirLock struct {
	mu     sync.Mutex
	handle syscall.Handle
	held   bool
	path   string
}

// acquireDirLock creates dir if needed, opens <dir>/.lock without write or
// delete sharing, and takes an exclusive non-blocking LockFileEx lock on it.
func acquireDirLock(dir string) (*dirLock, error) {
	return acquireDirLockWith(dir, getFileAttributeTagInfo)
}

// acquireDirLockWith is acquireDirLock with the reparse tag query supplied by
// the caller.
func acquireDirLockWith(dir string, queryTag tagInfoQuery) (*dirLock, error) {
	if dir == "" {
		return nil, fmt.Errorf("%w: empty data path", ErrInvalidConfig)
	}
	if err := os.MkdirAll(dir, 0o700); err != nil {
		return nil, fmt.Errorf("node: create data dir %q: %w", dir, err)
	}
	lockPath := filepath.Join(dir, LockFilename)

	h, err := openLockFile(lockPath)
	if err != nil {
		// Another process has .lock open for writing (an earlier release, or
		// go-zenon's tsdb/fileutil.Flock, which opens it with share mode 0),
		// or holds it with sharing that excludes this open (a running znnd of
		// this release, or one Windows is still tearing down).
		if errors.Is(err, errorSharingViolation) || errors.Is(err, errorLockViolation) {
			return nil, fmt.Errorf("%w: %s", ErrDataDirLocked, lockPath)
		}
		return nil, fmt.Errorf("node: open lock file %q: %w", lockPath, err)
	}

	info, err := lockFileAttributes(h, queryTag)
	if err != nil {
		_ = syscall.CloseHandle(h)
		return nil, fmt.Errorf("node: query lock file %q: %w", lockPath, err)
	}
	if !isPlainLockFile(info) {
		_ = syscall.CloseHandle(h)
		return nil, fmt.Errorf("node: lock file %q (attributes 0x%x, reparse tag 0x%x): %w",
			lockPath, info.FileAttributes, info.ReparseTag, errLockFileNotRegular)
	}

	// The handle is synchronous, so LockFileEx completes before returning and
	// the OVERLAPPED value only carries the range offset (0).
	err = lockFileEx(h, lockfileExclusiveLock|lockfileFailImmediately, 0,
		lockRangeLow, lockRangeHigh, new(syscall.Overlapped))
	if err != nil {
		_ = syscall.CloseHandle(h)
		if errors.Is(err, errorLockViolation) {
			return nil, fmt.Errorf("%w: %s", ErrDataDirLocked, lockPath)
		}
		return nil, fmt.Errorf("node: LockFileEx %q: %w", lockPath, err)
	}

	return &dirLock{handle: h, held: true, path: lockPath}, nil
}

// openLockFile opens or creates path with CreateFileW.
//
// os.OpenFile always shares read and write access, so a second opener could
// write to the file while it is held, and a writer that opened it first (the
// earlier marker-file release) would not stop this open. Here:
//
//   - GENERIC_READ|GENERIC_WRITE with share mode FILE_SHARE_READ fails with
//     ERROR_SHARING_VIOLATION while another handle has write access or does
//     not share write access, and makes every later open for writing fail
//     the same way. Unlike share
//     mode 0, a reader that has .lock open and shares write access does not
//     block a start. No FILE_SHARE_DELETE, so .lock cannot be deleted or
//     renamed while held.
//   - OPEN_ALWAYS reuses an existing .lock without truncating it.
//   - FILE_FLAG_OPEN_REPARSE_POINT opens a symbolic link or junction itself
//     instead of its target, so the caller can reject it before locking.
//   - A nil SECURITY_ATTRIBUTES makes the handle non-inheritable, so a child
//     process can never keep the lock alive after this process exits.
func openLockFile(path string) (syscall.Handle, error) {
	p, err := syscall.UTF16PtrFromString(extendedLengthPath(path))
	if err != nil {
		return syscall.InvalidHandle, err
	}
	h, err := syscall.CreateFile(p,
		syscall.GENERIC_READ|syscall.GENERIC_WRITE,
		syscall.FILE_SHARE_READ,
		nil,
		syscall.OPEN_ALWAYS,
		syscall.FILE_ATTRIBUTE_NORMAL|syscall.FILE_FLAG_OPEN_REPARSE_POINT,
		0)
	// OPEN_ALWAYS on an existing file succeeds with ERROR_ALREADY_EXISTS as
	// the last error; only an invalid handle is a failure.
	if h == syscall.InvalidHandle {
		if err == nil {
			err = syscall.EINVAL
		}
		return syscall.InvalidHandle, err
	}
	return h, nil
}

// isPlainLockFile reports whether the opened .lock is safe to lock: not a
// directory, and not a reparse point that names another file (symbolic link,
// junction). Other reparse points, such as cloud-file placeholders in a synced
// folder, are the file itself and are accepted.
func isPlainLockFile(info fileAttributeTagInfo) bool {
	if info.FileAttributes&syscall.FILE_ATTRIBUTE_DIRECTORY != 0 {
		return false
	}
	if info.FileAttributes&syscall.FILE_ATTRIBUTE_REPARSE_POINT != 0 &&
		info.ReparseTag&reparseTagNameSurrogate != 0 {
		return false
	}
	return true
}

// extendedLengthPath adds the \\?\ prefix to a path of maxShortPath or more
// characters, as os.OpenFile does, so a long DataPath that Pebble can open is
// also one whose .lock can be opened with CreateFileW.
func extendedLengthPath(path string) string {
	if len(path) < maxShortPath || strings.HasPrefix(path, `\\?\`) || strings.HasPrefix(path, `\\.\`) {
		return path
	}
	abs, err := filepath.Abs(path)
	if err != nil {
		return path
	}
	if strings.HasPrefix(abs, `\\`) {
		return `\\?\UNC\` + abs[2:]
	}
	return `\\?\` + abs
}

// Release unlocks and closes the lock handle. Idempotent. The file is left in
// place, as on Unix.
func (l *dirLock) Release() error {
	if l == nil {
		return nil
	}
	l.mu.Lock()
	defer l.mu.Unlock()
	if !l.held {
		return nil
	}
	h := l.handle
	l.held = false
	l.handle = syscall.InvalidHandle
	unlockErr := unlockFileEx(h, 0, lockRangeLow, lockRangeHigh, new(syscall.Overlapped))
	closeErr := syscall.CloseHandle(h)
	if unlockErr != nil {
		return fmt.Errorf("node: UnlockFileEx %q: %w", l.path, unlockErr)
	}
	if closeErr != nil {
		return fmt.Errorf("node: close lock file %q: %w", l.path, closeErr)
	}
	return nil
}
