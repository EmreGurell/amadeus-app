//go:build !unix

package gwtemp

import "os"

// No file locks here: the sweep falls back to the process id alone, which
// treats every process as alive on these platforms (nothing is swept).
func tryLock(*os.File) error { return nil }

const lockSupported = false
