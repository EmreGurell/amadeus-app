package tools

import (
	"fmt"
	"os"
	"time"

	"golang.org/x/sys/unix"
)

// markDownloaded tells macOS the file came from the internet, as a browser
// does: a program in it is checked before it runs. Best effort.
func markDownloaded(f *os.File) {
	_ = unix.Fsetxattr(int(f.Fd()), "com.apple.quarantine", fmt.Appendf(nil, "0081;%x;Amadeus;", time.Now().Unix()), 0)
}
