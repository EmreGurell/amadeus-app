//go:build unix

package claudesessions

import (
	"os"
	"syscall"
)

// readNoFollow opens read-only. O_NOFOLLOW refuses a final symbolic link
// and O_NONBLOCK keeps a FIFO from blocking the open.
const readNoFollow = os.O_RDONLY | syscall.O_NOFOLLOW | syscall.O_NONBLOCK

// openNoFollow opens path with it.
func openNoFollow(path string) (*os.File, error) {
	return os.OpenFile(path, readNoFollow, 0)
}
