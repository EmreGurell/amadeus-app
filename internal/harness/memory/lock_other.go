//go:build !(darwin || linux || freebsd || netbsd || openbsd || dragonfly)

package memory

import "os"

// crossProcessLock: no flock here (Windows, and Unix systems without it in
// the syscall package). The store still orders this process's own writers -
// every Store on the same root - with the root's in-process lock (edit.go);
// two processes on one directory are not ordered.
const crossProcessLock = false

func tryFileLock(*os.File) (bool, error) { return true, nil }

func unlockFile(*os.File) error { return nil }
