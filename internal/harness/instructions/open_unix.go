//go:build unix

package instructions

import (
	"os"
	"syscall"
)

// openNoFollow opens path read-only. O_NOFOLLOW refuses a final symlink and
// O_NONBLOCK keeps a FIFO from blocking the open; openRegular then rejects
// anything that is not a regular file.
func openNoFollow(path string) (*os.File, error) {
	return os.OpenFile(path, os.O_RDONLY|syscall.O_NOFOLLOW|syscall.O_NONBLOCK, 0)
}
