//go:build unix

package httpapi

import (
	"os"
	"syscall"
)

// openAttachmentNoFollow opens path read-only. O_NOFOLLOW refuses a final
// symbolic link and O_NONBLOCK keeps a FIFO from blocking the open.
func openAttachmentNoFollow(path string) (*os.File, error) {
	return os.OpenFile(path, os.O_RDONLY|syscall.O_NOFOLLOW|syscall.O_NONBLOCK, 0)
}

// fileLinkCount is info's hard link count; known is false where the platform
// does not say.
func fileLinkCount(info os.FileInfo) (links uint64, known bool) {
	st, ok := info.Sys().(*syscall.Stat_t)
	if !ok {
		return 0, false
	}
	return uint64(st.Nlink), true
}
