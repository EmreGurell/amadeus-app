//go:build unix

package gwtemp

import (
	"os"
	"syscall"
)

// tryLock takes an exclusive, non-blocking lock on f. The lock lives as long as
// the open file: a gateway that is killed releases it, so a held lock means the
// directory's owner is running (a reused pid cannot fake that).
func tryLock(f *os.File) error {
	return syscall.Flock(int(f.Fd()), syscall.LOCK_EX|syscall.LOCK_NB)
}

// lockSupported reports whether tryLock means something here.
const lockSupported = true
