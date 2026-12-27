package checkpoint

import (
	"os"
	"syscall"
)

// syncData pushes f's data to the drive with a plain fsync. On macOS
// File.Sync is F_FULLFSYNC (a drive cache flush); the manifest's full sync
// that follows flushes this data too (see syncKind).
func syncData(f *os.File) error {
	for {
		err := syscall.Fsync(int(f.Fd()))
		if err != syscall.EINTR {
			return err
		}
	}
}
