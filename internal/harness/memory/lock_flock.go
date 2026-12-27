//go:build darwin || linux || freebsd || netbsd || openbsd || dragonfly

package memory

import (
	"errors"
	"os"
	"syscall"
)

// crossProcessLock: on this platform the store's lock is an advisory flock
// on the lock file, so two processes on one directory (the gateway and
// `amadeus chat`, two gateways by mistake) take turns too.
const crossProcessLock = true

// tryFileLock takes an exclusive flock on f without blocking; false when
// another open file description holds it.
func tryFileLock(f *os.File) (bool, error) {
	for {
		err := syscall.Flock(int(f.Fd()), syscall.LOCK_EX|syscall.LOCK_NB)
		switch {
		case err == nil:
			return true, nil
		case errors.Is(err, syscall.EWOULDBLOCK):
			return false, nil
		case errors.Is(err, syscall.EINTR):
			continue
		default:
			return false, err
		}
	}
}

// unlockFile releases the flock. Closing f would release it as well; the
// explicit unlock keeps the order obvious.
func unlockFile(f *os.File) error { return syscall.Flock(int(f.Fd()), syscall.LOCK_UN) }
