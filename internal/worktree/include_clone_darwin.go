package worktree

import (
	"os"

	"golang.org/x/sys/unix"
)

// cloneInto makes name in dir a copy-on-write clone of in: no data is copied and
// no space is used until one of the two changes. False where the volume cannot
// (or the name is taken); the caller then copies.
func cloneInto(in, dir *os.File, name string) bool {
	return unix.Fclonefileat(int(in.Fd()), int(dir.Fd()), name, 0) == nil
}

// cloneDirInto clones the directory name of from, with everything in it, into to.
// A var for tests of the copy that volumes without clones get.
var cloneDirInto = func(from, to *os.File, name string) bool {
	return unix.Clonefileat(int(from.Fd()), name, int(to.Fd()), name, unix.CLONE_NOFOLLOW) == nil
}
