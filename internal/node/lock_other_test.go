//go:build !unix && !windows

package node

// staleLockReuseSupported is false for the lock_other.go fallback: its O_EXCL
// marker fails closed, so a .lock left behind by an unclean exit blocks the
// next start until an operator removes it.
const staleLockReuseSupported = false
