//go:build unix

package lsp

import (
	"os"
	"syscall"
)

// openNoFollow: O_NOFOLLOW refuses a link in the last component, O_NONBLOCK
// keeps a FIFO from blocking the open (the caller's fstat then refuses it).
func openNoFollow(path string) (*os.File, error) {
	return os.OpenFile(path, os.O_RDONLY|syscall.O_NOFOLLOW|syscall.O_NONBLOCK, 0)
}
