//go:build darwin || linux

package accounts

import (
	"os"
	"syscall"
)

const codexHomeOwnershipSupported = true

func codexHomeOwnedByCurrentUser(info os.FileInfo) bool {
	stat, ok := info.Sys().(*syscall.Stat_t)
	return ok && stat.Uid == uint32(os.Geteuid())
}
