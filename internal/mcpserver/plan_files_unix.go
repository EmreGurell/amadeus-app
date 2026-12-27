//go:build !windows

package mcpserver

import (
	"os"
	"syscall"
)

// linkCount is how many directory entries name the file.
func linkCount(info os.FileInfo) uint64 {
	if st, ok := info.Sys().(*syscall.Stat_t); ok {
		return uint64(st.Nlink)
	}
	return 1
}

// noFollow makes opening a symbolic link fail instead of following it, at the
// moment of the open (a check before it would leave a gap), and keeps opening
// a FIFO that was swapped in from waiting for a writer.
const noFollow = syscall.O_NOFOLLOW | syscall.O_NONBLOCK

const planFilesSupported = true
